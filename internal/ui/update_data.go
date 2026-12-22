package ui

import (
	"fmt"
	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/agmonetti/lazyteams/internal/teams"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) handleMessagesMsg(msg messagesMsg) (tea.Model, tea.Cmd) {
	if msg.conversationID != "" && msg.conversationID != m.loadedConvID {
		// A response for a conversation the user has since navigated away
		// from (e.g. a background refresh of the previous chat finishing
		// after a newer one was opened) must not clobber the current state.
		return m, nil
	}

	// Capture the currently selected DM message's ID before the list is
	// replaced below. Messages are newest-first, so a refresh that prepends
	// a new message shifts every older message's index by one; following
	// the ID instead of the raw index keeps the selection on the same
	// message instead of silently landing on whatever is now at that index.
	prevSelectedID := ""
	if m.workspace == WorkspaceDMs && m.cursorMode {
		if validOld := validDMMessages(m.messages); m.messageCursor >= 0 && m.messageCursor < len(validOld) {
			prevSelectedID = validOld[m.messageCursor].ID
		}
	}

	m.messages = msg.messages
	m.messagesBackwardLink = msg.backwardLink
	m.loadingMore = false
	m.loading = false

	var cmds []tea.Cmd

	if m.viewMode == ModeChat {
		pendingTarget := m.pendingThreadOpenID
		m.pendingThreadOpenID = ""

		// Chats have no reply-chain threading like channels do, so landing on
		// the exact message means positioning the cursor on it in the flat
		// message list instead of opening a thread view.
		landedOnChatCursor := false
		if pendingTarget != "" && m.workspace == WorkspaceDMs {
			validMsgs := validDMMessages(m.messages)
			for i, candidate := range validMsgs {
				if candidate.ID == pendingTarget {
					m.messageCursor = i
					m.cursorMode = true
					landedOnChatCursor = true
					break
				}
			}
		} else if prevSelectedID != "" {
			validMsgs := validDMMessages(m.messages)
			found := false
			for i, candidate := range validMsgs {
				if candidate.ID == prevSelectedID {
					m.messageCursor = i
					found = true
					break
				}
			}
			if !found && m.messageCursor >= len(validMsgs) {
				m.messageCursor = len(validMsgs) - 1
				if m.messageCursor < 0 {
					m.messageCursor = 0
				}
			}
		}

		var content string
		msgsToRender := m.messages
		if m.searchQuery != "" {
			msgsToRender = m.filterMessages(m.messages, m.searchQuery)
		}

		if m.workspace == WorkspaceDMs {
			content = formatMessagesDM(msgsToRender, m.viewport.Width, m.userName, m.selfID, m.messageCursor, m.cursorMode, m.activeSearchCursor())
		} else {
			content = formatMessagesWithCursor(msgsToRender, m.viewport.Width, m.messageCursor, m.cursorMode, m.activeSearchCursor())
		}
		atBottom := m.viewport.AtBottom()
		m.viewport.SetContent(content)
		if landedOnChatCursor {
			cursorLine := 0
			for i, line := range strings.Split(content, "\n") {
				if strings.HasPrefix(line, symCursor) {
					cursorLine = i
					break
				}
			}
			target := cursorLine - m.viewport.Height/2
			if target < 0 {
				target = 0
			}
			m.viewport.SetYOffset(target)
			m.forceScrollBottom = false
		} else if atBottom || m.forceScrollBottom {
			m.viewport.GotoBottom()
			m.forceScrollBottom = false
		}

		justOpenedThread := false
		if pendingTarget != "" && m.workspace != WorkspaceDMs {
			for _, candidate := range m.messages {
				if candidate.ID == pendingTarget {
					m.threadParentID = candidate.ID
					m.threadParentMsg = candidate
					m.showThread = true
					m.threadCursor = 0
					justOpenedThread = true
					break
				}
			}
		}

		if m.showThread {
			replies := repliesFor(m.messages, m.threadParentID)
			threadContent := formatThread(m.threadParentMsg, replies, m.threadViewport.Width, m.userName, m.threadCursor, true)
			m.threadViewport.SetContent(threadContent)
			if justOpenedThread {
				m.threadViewport.GotoTop()
			}
		}

		// Mark conversation as read (fire-and-forget)
		if len(m.messages) > 0 {
			lastMsg := m.messages[0] // messages are newest-first
			cmds = append(cmds, markAsReadCmd(m.client, m.loadedConvID, lastMsg))
		}
		// Viewing a chat also clears its activity items, as in Teams. Channels
		// are left out: their replies only show in the thread pane.
		for i := range m.notifications {
			if n := &m.notifications[i]; m.workspace == WorkspaceDMs && !n.IsRead && n.SourceThread == m.loadedConvID {
				n.IsRead = true
				cmds = append(cmds, markNotifReadCmd(m.client, n.ID))
			}
		}
	} else if m.viewMode == ModeFiles && m.workspace == WorkspaceDMs {
		// Carry the cursor and the multi-download marks over by file key, so a
		// poll that adds or drops attachments keeps them on the same files.
		sameConv := m.dmFilesConvID == m.loadedConvID
		curKey := ""
		marked := make(map[string]bool)
		if sameConv {
			if m.selectedFile >= 0 && m.selectedFile < len(m.files) {
				curKey = dmFileKey(m.files[m.selectedFile])
			}
			for i, on := range m.selectedFiles {
				if on && i >= 0 && i < len(m.files) {
					marked[dmFileKey(m.files[i])] = true
				}
			}
		}
		m.files = teams.AggregateChatAttachments(m.messages)
		m.dmFilesConvID = m.loadedConvID
		m.selectedFile = 0
		m.selectedFiles = make(map[int]bool)
		for i, f := range m.files {
			key := dmFileKey(f)
			if curKey != "" && key == curKey {
				m.selectedFile = i
			}
			if marked[key] {
				m.selectedFiles[i] = true
			}
		}
		if !m.previewing {
			m.viewport.SetContent(renderFilesContent(&m))
			if sameConv {
				ensureSelectedFileVisible(&m)
			} else {
				m.viewport.GotoTop()
			}
		}
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleChatsMsg(msg chatsMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	m.chats = msg.chats
	// Sort: personal notes first, then oneOnOne, then group, then meeting
	selfChatID := ""
	if m.selfID != "" {
		selfChatID = fmt.Sprintf("19:%s_%s@unq.gbl.spaces", m.selfID, m.selfID)
	}
	sortChats(m.chats, m.chatUnread, selfChatID)
	m.chatsLoaded = true
	m.chatErr = nil
	m.loading = false
	m.selectedChat = 0

	// Trigger presence immediately when loading chats
	seen := make(map[string]struct{})
	var ids []string
	if m.selfID != "" {
		seen[m.selfID] = struct{}{}
		ids = append(ids, m.selfID)
	}
	for _, ch := range m.chats {
		for _, u := range ch.Members {
			if u.UserID != "" {
				if _, ok := seen[u.UserID]; !ok {
					seen[u.UserID] = struct{}{}
					ids = append(ids, u.UserID)
				}
			}
		}
	}
	if len(ids) > 0 {
		cmds = append(cmds, pollPresenceCmd(m.client, ids))
	}

	// Fire unread checks for all chats
	for _, ch := range m.chats {
		cmds = append(cmds, checkUnreadCmd(m.client, ch))
	}

	// Chain async self-discovery, passing the cache if available
	if m.selfID != "" {
		cachedID := m.prefs.SelfChatIDs[m.selfID]
		cmds = append(cmds, discoverSelfChatCmd(m.client, m.selfID, cachedID))
		return m, tea.Batch(cmds...)
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleTeamsMsg(msg teamsMsg) (tea.Model, tea.Cmd) {
	m.teams = msg.teams
	m.teamsLoaded = true
	m.loading = false
	if len(m.teams) > 0 {
		if m.selectedTeam < 0 || m.selectedTeam >= len(m.teams) {
			m.selectedTeam = 0
		}
		// Ensure selectedTeam respects visibility preference
		teamIsVisible := (m.showHidden && contains(m.prefs.HiddenTeams, m.teams[m.selectedTeam].ID)) ||
			(!m.showHidden && !contains(m.prefs.HiddenTeams, m.teams[m.selectedTeam].ID))
		if !teamIsVisible {
			for i, t := range m.teams {
				isHidden := contains(m.prefs.HiddenTeams, t.ID)
				if (m.showHidden && isHidden) || (!m.showHidden && !isHidden) {
					m.selectedTeam = i
					break
				}
			}
		}
		m.loading = true
		m.teamMembers = nil
		return m, loadChannelsCmd(m.client, m.teams[m.selectedTeam].ID)
	} else {
		m.selectedTeam = 0
		m.channels = nil
	}
	return m, nil
}

func (m Model) handleChannelsMsg(msg channelsMsg) (tea.Model, tea.Cmd) {
	if len(m.teams) == 0 || m.selectedTeam >= len(m.teams) || msg.teamID != m.teams[m.selectedTeam].ID {
		return m, nil // stale response, discard
	}
	m.channels = msg.channels
	m.selectedChan = 0
	teamID := m.teams[m.selectedTeam].ID
	hidden := m.prefs.HiddenChannels[teamID]
	for i, c := range m.channels {
		isHidden := contains(hidden, c.ID)
		if (m.showHiddenChannels && isHidden) || (!m.showHiddenChannels && !isHidden) {
			m.selectedChan = i
			break
		}
	}
	m.messages = nil
	m.channelErr = nil
	m.loading = false
	// Populate the channelID → teamID map and find General threadId
	for _, ch := range msg.channels {
		m.channelToTeam[ch.ID] = msg.teamID
		if strings.EqualFold(ch.DisplayName, "General") {
			m.teamThreadID = ch.ID
		}
	}

	// Finish a notification jump that had to load this team's channels first
	// (see the "o" key handler): select the target channel by ID and load
	// its messages, instead of leaving the default-visible channel selected.
	if m.pendingChannelOpenID != "" {
		target := m.pendingChannelOpenID
		m.pendingChannelOpenID = ""
		for i, c := range m.channels {
			if c.ID == target {
				m.selectedChan = i
				m.loadedConvID = target
				m.loading = true
				m.messagesBackwardLink = ""
				m.loadingMore = false
				return m, loadMessagesCmd(m.client, msg.teamID, target, 200)
			}
		}
		// Target channel no longer exists; drop the thread-open request too.
		m.pendingThreadOpenID = ""
	}
	return m, nil
}

// dmFileKey identifies a DM attachment across message polls. Attachments
// aggregated from messages carry no drive ID, so fall back to their URL,
// which AggregateChatAttachments already deduplicates on.
func dmFileKey(f graph.DriveItem) string {
	if f.ID != "" {
		return f.ID
	}
	return f.WebUrl
}

func (m Model) handleFilesMsg(msg filesMsg) (tea.Model, tea.Cmd) {
	// Keep the current selection when this is a background auto-refresh
	var prevID, prevRemoteID string
	preserving := msg.preserve && m.selectedFile >= 0 && m.selectedFile < len(m.files)
	if preserving {
		prevID = m.files[m.selectedFile].ID
		if m.files[m.selectedFile].RemoteItem != nil {
			prevRemoteID = m.files[m.selectedFile].RemoteItem.ID
		}
	}

	// Discard stale responses from a previous folder level. A root response is
	// only valid when the user is actually at the channel root; otherwise it
	// would overwrite the nested folder's listing while leaving the breadcrumb
	// intact, desynchronizing the title from the content.
	if msg.folderID != "" {
		expectedKey := ""
		rootKey := ""
		if len(m.folderStack) > 0 {
			expectedKey = m.folderStack[len(m.folderStack)-1].ID
		}
		if m.selectedChan < len(m.channels) {
			rootKey = "root:" + m.channels[m.selectedChan].ID
		}
		atRoot := len(m.folderStack) == 0
		if msg.folderID != expectedKey && !(atRoot && msg.folderID == rootKey) {
			return m, nil
		}
		m.folderCache[msg.folderID] = msg.files
	}

	m.files = msg.files
	m.loading = false
	m.filesRefreshing = false
	m.selectedFile = 0
	if preserving && prevID != "" {
		for i, f := range msg.files {
			match := f.ID == prevID
			if prevRemoteID != "" && f.RemoteItem != nil && f.RemoteItem.ID == prevRemoteID {
				match = true
			}
			if match {
				m.selectedFile = i
				break
			}
		}
	}
	m.selectedFiles = make(map[int]bool)

	m.viewport.SetContent(renderFilesContent(&m))
	if preserving {
		// Background refresh: keep the scroll position, only nudging it so
		// the preserved selection stays on screen.
		ensureSelectedFileVisible(&m)
	} else {
		m.viewport.GotoTop()
	}
	return m, nil
}

func (m Model) handleTickMsg(_ tickMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	// Poll: refresh chats if we're in DMs and the loaded conversation is still open
	cmds = append(cmds, pollChatsCmd(m.client))
	if !m.notificationsRefreshing {
		m.notificationsRefreshing = true
		cmds = append(cmds, pollNotificationsCmd(m.client))
	}
	// Refresh messages if a conversation is open and the user isn't typing.
	// DM files are aggregated from messages, so they refresh together.
	if m.loadedConvID != "" && !m.isTyping && !m.focusLeft &&
		(m.viewMode == ModeChat || (m.viewMode == ModeFiles && m.workspace == WorkspaceDMs)) {
		m.messagesBackwardLink = ""
		m.loadingMore = false
		cmds = append(cmds, loadMessagesCmd(m.client, "", m.loadedConvID, 200))
	}

	// Self-healing: retry loads that failed silently at startup. selfID is
	// the linchpin for DM names and unread state; teams have no polling of
	// their own. The retries are rate-limited and bounded so a genuinely
	// empty account or a permanent failure does not hammer the API.
	now := time.Now()
	if m.retrySelfIDDue(now) {
		m.selfIDRetryCount++
		m.selfIDRetryUntil = now.Add(selfRetryInterval)
		cmds = append(cmds, loadMeCmd(m.client))
	} else if m.selfID != "" && m.selfIDRetryCount > 0 {
		m.selfIDRetryCount = 0
	}
	if m.retryTeamsDue(now) {
		m.teamsRetryCount++
		m.teamsRetryUntil = now.Add(selfRetryInterval)
		cmds = append(cmds, loadTeamsCmd(m.client))
	} else if m.teamsLoaded && m.teamsRetryCount > 0 {
		m.teamsRetryCount = 0
	}

	// Re-schedule the next tick
	cmds = append(cmds, refreshTickCmd())
	return m, tea.Batch(cmds...)
}

// retrySelfIDDue reports whether the tick should re-issue loadMeCmd because
// the self ID is still missing and the retry budget/rate limit allows it.
func (m Model) retrySelfIDDue(now time.Time) bool {
	return m.selfID == "" && m.client != nil && m.client.Credentials().Graph.Token != "" && m.selfIDRetryCount < maxSelfRetries && !now.Before(m.selfIDRetryUntil) && !m.tokenRenewing
}

// retryTeamsDue reports whether the tick should re-issue loadTeamsCmd because
// the teams list has not been loaded successfully yet and the retry
// budget/rate limit allows it.
func (m Model) retryTeamsDue(now time.Time) bool {
	return !m.teamsLoaded && m.client != nil && m.client.Credentials().Graph.Token != "" && m.teamsRetryCount < maxSelfRetries && !now.Before(m.teamsRetryUntil) && !m.tokenRenewing && !m.loading
}

func (m Model) handlePresenceMsg(_ presenceTickMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	// Presence poll: always include selfID, others only in DMs
	seen := make(map[string]struct{})
	var ids []string
	if m.selfID != "" {
		seen[m.selfID] = struct{}{}
		ids = append(ids, m.selfID)
	}
	if m.workspace == WorkspaceDMs && len(m.chats) > 0 {
		for _, ch := range m.chats {
			for _, u := range ch.Members {
				if u.UserID != "" {
					if _, ok := seen[u.UserID]; !ok {
						seen[u.UserID] = struct{}{}
						ids = append(ids, u.UserID)
					}
				}
			}
		}
	}
	if len(ids) > 0 {
		cmds = append(cmds, pollPresenceCmd(m.client, ids))
	}
	cmds = append(cmds, refreshPresenceTickCmd())
	return m, tea.Batch(cmds...)
}

func (m Model) handlePresenceResultMsg(msg presenceTickResultMsg) (tea.Model, tea.Cmd) {
	for k, v := range msg.presences {
		// Graph propagates preferred-presence changes slowly ("a few minutes"
		// per the official docs). Within that window a refresh would return the
		// stale effective presence and overwrite the value the user just chose,
		// so the optimistic value is kept until propagation settles.
		if k == m.selfID && m.preferredPresence != "" &&
			time.Since(m.preferredPresenceSetAt) < presencePropagationWindow {
			continue
		}
		m.presence[k] = v
	}
	return m, nil
}

func (m Model) handleNotificationsMsg(msg notificationsMsg) (tea.Model, tea.Cmd) {
	updateNotifications(&m, msg.items)
	m.notificationsRefreshing = false
	return m, nil
}

func (m Model) handlePollNotificationsMsg(msg pollNotificationsMsg) (tea.Model, tea.Cmd) {
	m.notificationsRefreshing = false
	if msg.err != nil {
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, "notif")
		}
		return m, nil
	}
	updateNotifications(&m, msg.items)
	return m, nil
}

func updateNotifications(m *Model, items []graph.NotificationItem) {
	selectedID := ""
	if m.selectedNotif >= 0 && m.selectedNotif < len(m.filteredNotifications()) {
		selectedID = m.filteredNotifications()[m.selectedNotif].ID
	}

	m.notifications = items
	m.notifLoaded = true
	m.notifErr = nil
	m.notificationsRefreshing = false
	filtered := m.filteredNotifications()
	if selectedID != "" {
		for i, item := range filtered {
			if item.ID == selectedID {
				m.selectedNotif = i
				return
			}
		}
	}
	if m.selectedNotif >= len(filtered) {
		m.selectedNotif = len(filtered) - 1
	}
	if m.selectedNotif < 0 {
		m.selectedNotif = 0
	}
}

func (m Model) handlePollChatsMsg(msg pollChatsMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.chatErr = msg.err
		if is401(msg.err) {
			// The chat list comes from Graph, not from the Teams Web token.
			return m, queueTokenRenewal(&m, CapabilityGraph)
		}
		return m, nil
	}
	if len(msg.chats) == 0 {
		return m, nil
	}
	m.chatErr = nil
	m.chatsLoaded = true

	// Preserve the currently selected chat across the refresh
	var currID string
	if m.selectedChat >= 0 && m.selectedChat < len(m.chats) {
		currID = m.chats[m.selectedChat].ID
	}

	// Detect chats that did not exist in the previous poll (new DMs)
	oldChats := m.chats
	existing := make(map[string]struct{}, len(oldChats))
	for _, c := range oldChats {
		existing[c.ID] = struct{}{}
	}
	var newChats []graph.Chat
	for _, c := range msg.chats {
		if _, ok := existing[c.ID]; !ok {
			newChats = append(newChats, c)
		}
	}

	m.chats = msg.chats
	selfChatID := ""
	if m.selfID != "" {
		selfChatID = fmt.Sprintf("19:%s_%s@unq.gbl.spaces", m.selfID, m.selfID)

		// Re-apply the discovered "Personal notes" chat ID: GetChats returns the
		// placeholder id, and the hot-update from selfChatDiscoveredMsg would
		// otherwise be lost on every poll.
		if cachedID := m.prefs.SelfChatIDs[m.selfID]; cachedID != "" {
			for i := range m.chats {
				if m.chats[i].Topic == "Personal notes (You)" && m.chats[i].ID != cachedID {
					m.chats[i].ID = cachedID
				}
			}
		}
	}

	// Merge back chats that exist locally but not yet in the Graph response
	// (e.g. a DM just created by the app) so they don't blink out of the list.
	inFresh := make(map[string]struct{}, len(m.chats))
	for _, c := range m.chats {
		inFresh[c.ID] = struct{}{}
	}
	for _, c := range oldChats {
		if _, ok := inFresh[c.ID]; !ok {
			m.chats = append(m.chats, c)
			inFresh[c.ID] = struct{}{}
		}
	}

	sortChats(m.chats, m.chatUnread, selfChatID)
	if currID != "" {
		for i, c := range m.chats {
			if c.ID == currID {
				m.selectedChat = i
				break
			}
		}
	}

	var cmds []tea.Cmd
	if m.selfID != "" {
		for _, ch := range newChats {
			cmds = append(cmds, checkUnreadCmd(m.client, ch))
		}
	}
	return m, tea.Batch(cmds...)
}
