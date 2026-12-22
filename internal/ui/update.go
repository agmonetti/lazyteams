package ui

import (
	"errors"
	"fmt"
	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/agmonetti/lazyteams/internal/teams"
	"github.com/agmonetti/lazyteams/internal/ui/components/directorypicker"
	"github.com/agmonetti/lazyteams/internal/version"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	var cmd tea.Cmd

	// Ctrl+C must shut down owned helpers even while a popup or editor has
	// captured normal key handling.
	if key, ok := msg.(tea.KeyMsg); ok && key.Type == tea.KeyCtrlC {
		if m.updateStage == "installing" {
			// Do not terminate the process midway through the paired commit.
			return m, nil
		}
		m.Close()
		return m, tea.Quit
	}

	// Update confirmation and installation take precedence over typing and
	// workspace keys; no other command can start a second install.
	if m.updateStage != "" {
		if key, ok := msg.(tea.KeyMsg); ok {
			switch m.updateStage {
			case "confirm":
				switch key.String() {
				case "y", "enter":
					m.updateStage = "installing"
					return m, installUpdateCmd(m.latestVersion)
				case "n", "esc":
					m.updateStage = ""
				}
			case "done":
				return m, nil
			case "error":
				if key.String() == "enter" || key.String() == "esc" {
					m.updateStage = ""
				}
			}
			return m, nil
		}
	}

	// Insert mode — intercepts first
	if m.isTyping {
		newModel, keyCmd, consumed := m.handleInsertMode(msg)
		if consumed {
			modelWithHeight := newModel.(Model)
			modelWithHeight.recalculateViewportHeight()
			return modelWithHeight, keyCmd
		}
		m = newModel.(Model)
		cmds = append(cmds, keyCmd)
	}

	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// After setting m.width and m.height:
		if m.width < 120 {
			m.mobileMode = true
			m.showFileInfo = false
		} else {
			m.mobileMode = false
		}
		// Width: real overhead = 2 per panel (border) × 2 panels = 4
		// + 1 col margin for Kitty = 5 total
		available := m.width - 5
		leftOuterWidth := available / 3
		rightOuterWidth := available - leftOuterWidth
		leftInnerWidth := leftOuterWidth - 2
		rightInnerWidth := rightOuterWidth - 2
		panelOuterHeight := m.height - 6
		if m.mobileMode {
			panelOuterHeight = m.height - 2
		}
		if panelOuterHeight < 2 {
			panelOuterHeight = 2
		}
		leftInnerHeight := panelOuterHeight - 2

		var mobileInnerWidth int
		if m.mobileMode {
			mobileWidth := m.width - 2
			if mobileWidth < 20 {
				mobileWidth = 20
			}
			mobileInnerWidth = mobileWidth - 2
			m.input.SetWidth(mobileInnerWidth - 2)
		} else {
			m.input.SetWidth(rightInnerWidth - 2)
		}

		if !m.ready {
			if m.mobileMode {
				m.viewport = viewport.New(mobileInnerWidth, 5)
				m.leftVp = viewport.New(mobileInnerWidth, leftInnerHeight)
				m.threadViewport = viewport.New(mobileInnerWidth, 5)
			} else {
				m.viewport = viewport.New(rightInnerWidth, 5)
				m.leftVp = viewport.New(leftInnerWidth, leftInnerHeight)
				m.threadViewport = viewport.New(rightInnerWidth, 5)
			}
			m.ready = true
		} else {
			if m.mobileMode {
				m.viewport.Width = mobileInnerWidth
				m.threadViewport.Width = mobileInnerWidth
				m.leftVp.Width = mobileInnerWidth
			} else {
				m.viewport.Width = rightInnerWidth
				m.threadViewport.Width = rightInnerWidth
				m.leftVp.Width = leftInnerWidth
			}
			m.leftVp.Height = leftInnerHeight
		}

		m.recalculateViewportHeight()

		// Re-wrap existing content with the new width
		if m.ready {
			if m.viewMode == ModeChat && len(m.messages) > 0 {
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
				m.viewport.SetContent(content)
			} else if m.viewMode == ModeFiles && !m.previewing {
				m.viewport.SetContent(renderFilesContent(&m))
				ensureSelectedFileVisible(&m)
			}
		}

	case previewResultMsg:
		m.loading = false
		if msg.status != "" {
			m.downloadStatus = msg.status
			m.downloadStatusID++
			if m.viewMode == ModeFiles {
				m.viewport.SetContent(renderFilesContent(&m))
			}
		}
		if msg.openBrowser {
			return m, clearStatusAfter(m.downloadStatusID)
		}
		if msg.err != nil {
			m.previewContent = fmt.Sprintf("Error loading preview: %v", msg.err)
		} else {
			// Add line numbers
			lines := strings.Split(msg.content, "\n")
			var numbered strings.Builder
			width := len(fmt.Sprintf("%d", len(lines)))
			for i, line := range lines {
				numbered.WriteString(fmt.Sprintf("%*d │ %s\n", width, i+1, sanitizeName(line)))
			}
			m.previewContent = numbered.String()
		}
		m.previewFileName = msg.fileName
		m.previewing = true
		m.viewport.SetContent(m.previewContent)
		m.viewport.GotoTop()
		return m, nil

	case errMsg:
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, detectExpiredToken(msg.err))
		}
		m.err = msg.err
		m.loading = false
		return m, nil

	case tokenCheckDoneMsg:
		if !m.tokenRenewing {
			m.tokenRenewalQueue = nil
			m.tokenRenewFailures = nil
			m.tokenRenewErr = ""
		}
		generation := m.credentialGeneration()
		for _, tokenType := range msg.expired {
			markRenewalAttempt(&m, tokenType, generation)
			enqueueTokenRenewal(&m, tokenType)
		}
		return m, startNextTokenRenewal(&m)

	case updateCheckMsg:
		if msg.notice != "" {
			m.updateNotice = msg.notice
			m.updateNoticeUntil = time.Now().Add(updateBannerDuration)
			return m, updateNoticeExpireCmd()
		}
		m.updateNotice = ""
		m.updateNoticeUntil = time.Time{}
		if msg.latest != "" && version.Compare(version.Version, msg.latest) < 0 {
			m.latestVersion = msg.latest
			m.updateBannerUntil = time.Now().Add(updateBannerDuration)
			return m, updateBannerExpireCmd()
		}
		return m, nil

	case updateBannerExpiredMsg:
		m.updateBannerUntil = time.Time{}
		return m, nil
	case updateNoticeExpiredMsg:
		m.updateNoticeUntil = time.Time{}
		return m, nil
	case updateInstallMsg:
		if errors.Is(msg.err, version.ErrUpdatePending) {
			// On Windows the temporary updater must wait for this executable
			// to exit. Its result is displayed after it restarts the app.
			m.updateStage = "done"
			m.updateErr = nil
			m.latestVersion = ""
			m.updateBannerUntil = time.Time{}
			m.pendingRestart = false
			return m, scheduleRestartCmd()
		}
		if msg.err != nil {
			m.updateStage = "error"
			m.updateErr = msg.err
			m.pendingRestart = false
			return m, nil
		}
		m.updateStage = "done"
		m.updateErr = nil
		m.latestVersion = ""
		m.updateBannerUntil = time.Time{}
		m.pendingRestart = true
		return m, scheduleRestartCmd()

	case updateRestartMsg:
		m.Close()
		m.shouldRestart = m.pendingRestart
		return m, tea.Quit

	case renewalTimerMsg:
		if !m.timerMatches(msg) {
			return m, scheduleNextRenewal(&m, time.Now())
		}
		if cmd := queueTokenRenewal(&m, msg.provider); cmd != nil {
			return m, cmd
		}
		return m, scheduleNextRenewal(&m, time.Now())

	case tea.ResumeMsg:
		// Only network failures are retryable on resume. Permission, interaction,
		// incompatibility and other terminal outcomes remain blocked.
		for key := range m.renewalRetryable {
			delete(m.renewalAttempted, key)
			delete(m.renewalRetryable, key)
		}
		return m, scheduleNextRenewal(&m, time.Now())

	case tokenRenewalTickMsg:
		if !m.tokenRenewing {
			m.tokenRenewalSpinnerActive = false
			return m, nil
		}
		m.tokenRenewalFrame = (m.tokenRenewalFrame + 1) % len(tokenRenewalSpinnerFrames)
		return m, renewalSpinnerTickCmd()

	case authEventMsg:
		if msg.err != nil {
			m.tokenRenewErr = msg.err.Error()
			return m, abortBatchStream(&m, msg.err)
		}
		if err := validateBatchEvent(&m, msg.event); err != nil {
			m.tokenRenewErr = err.Error()
			return m, abortBatchStream(&m, err)
		}
		if m.capabilities == nil {
			m.capabilities = make(map[string]CapabilityState)
		}
		if m.batchPublishedProviders == nil {
			m.batchPublishedProviders = make(map[string]bool)
		}
		if msg.event.Event == "credential_ready" {
			if msg.event.Provider == "edu" {
				// The helper's word is not enough: Assignments must accept it.
				m.eduRenewalPending = true
				m.assignLoaded = false
				m.assignErr = nil
			}
			m.batchReadyProvider = msg.event.Provider
			m.batchPublishedProviders[msg.event.Provider] = true
			clearRenewalRetryable(&m, msg.event.Provider, msg.event.Generation)
			return m, reloadTokensCmd(m.client, msg.event.Provider)
		}
		if msg.event.Event == "provider_failed" {
			if msg.event.Provider == "edu" {
				m.eduRenewalPending = false
				m.assignLoaded = true
				m.assignErr = fmt.Errorf("EDU token renewal failed: %s", msg.event.ErrorCode)
			}
			if _, ok := m.renewalAttemptGeneration[msg.event.Provider]; !ok {
				markRenewalAttempt(&m, msg.event.Provider, m.credentialGeneration())
			}
			m.setCapability(msg.event.Provider, capabilityStateForError(fmt.Errorf("%s", msg.event.ErrorCode)))
			recordBatchRenewalOutcome(&m, msg.event.Provider, msg.event.Generation, msg.event.ErrorCode)
			return m, readBatchEventCmd(&m)
		}
		if msg.event.Event == "interaction_required" {
			m.setCapability(msg.event.Provider, CapabilityInteractionNeeded)
			if msg.event.Provider == "edu" {
				m.eduRenewalPending = false
				m.assignLoaded = true
				m.assignErr = fmt.Errorf("EDU sign-in required — press Ctrl+L")
			}
			engine, _ := effectiveAuthEngine(m.prefs)
			m.interactionEngine = engine
			if _, ok := m.renewalAttemptGeneration[msg.event.Provider]; !ok {
				markRenewalAttempt(&m, msg.event.Provider, m.credentialGeneration())
			}
			if m.renewalFailureGeneration == nil {
				m.renewalFailureGeneration = make(map[string]uint64)
			}
			m.renewalFailureGeneration[msg.event.Provider] = m.credentialGeneration()
			clearRenewalRetryable(&m, msg.event.Provider, msg.event.Generation)
			m.refreshSilentRenewalStatus()
			return m, readBatchEventCmd(&m)
		}
		if msg.event.Event == "completed" || msg.event.Event == "cancelled" {
			// Keep draining stdout through EOF so a late event is rejected rather
			// than silently discarded, and only then wait for process cleanup.
			return m, readBatchEventCmd(&m)
		}
		return m, readBatchEventCmd(&m)

	case tokenRenewedMsg:
		if msg.tokenType == "batch" {
			m.renewalBatch = false
			m.batchProcess = nil
			eduUnresolved := !m.batchPublishedProviders["edu"] || (m.eduRenewalPending && m.batchStreamErr != nil)
			if m.batchRequestedProviders["edu"] && eduUnresolved && m.assignErr == nil {
				// The batch ended without a usable EDU credential: surface it
				// instead of leaving Assignments waiting on a discarded load.
				m.eduRenewalPending = false
				m.assignLoaded = true
				if msg.err != nil {
					m.assignErr = fmt.Errorf("EDU token renewal failed: %w", msg.err)
				}
			}
			m.tokenRenewing = false
			m.tokenRenewingType = ""
			if msg.err != nil {
				// Per-provider events carry retry semantics. The aggregate process
				// error must never guess one cause for every requested provider.
				m.tokenRenewErr = msg.err.Error()
			} else {
				if len(m.tokenRenewFailures) == 0 {
					m.tokenRenewErr = ""
				}
				if !m.hasInteractionBlockFor("") {
					m.interactionEngine = ""
				}
			}
			// Providers queued while this batch ran still need their renewal.
			if m.batchJobs == nil {
				m.tokenRenewalQueue = nil
			}
			for _, job := range m.batchJobs {
				finishTokenRenewal(&m, job)
			}
			m.batchJobs = nil
			m.refreshSilentRenewalStatus()
			if next := startNextTokenRenewal(&m); next != nil {
				return m, next
			}
			// Each successful provider was reloaded when its credential_ready
			// event arrived. Never replay unrelated providers at batch end.
			if renewal := scheduleNextRenewal(&m, time.Now()); renewal != nil {
				return m, renewal
			}
			return m, nil
		}
		finishTokenRenewal(&m, msg.tokenType)
		m.tokenRenewing = false
		m.tokenRenewingType = ""
		var cmds []tea.Cmd
		if msg.err != nil {
			m.tokenRenewErr = msg.err.Error()
			key := renewalAttemptKey(msg.tokenType, m.credentialGeneration())
			if isRetryableRenewalError(msg.err) {
				if m.renewalRetryable == nil {
					m.renewalRetryable = make(map[string]bool)
				}
				m.renewalRetryable[key] = true
			}
			if m.renewalFailureGeneration == nil {
				m.renewalFailureGeneration = make(map[string]uint64)
			}
			m.renewalFailureGeneration[msg.tokenType] = m.credentialGeneration()
			if !containsString(m.tokenRenewFailures, msg.tokenType) {
				m.tokenRenewFailures = append(m.tokenRenewFailures, msg.tokenType)
			}
			if msg.tokenType == "edu" {
				m.eduRenewalPending = false
				m.assignLoaded = true
				m.assignErr = fmt.Errorf("EDU token renewal failed: %w", msg.err)
			}
		} else {
			if msg.tokenType == "edu" {
				m.eduRenewalPending = true
				m.assignLoaded = false
				m.assignErr = nil
			} else {
				m.tokenRenewFailures = removeString(m.tokenRenewFailures, msg.tokenType)
			}
			delete(m.renewalFailureGeneration, msg.tokenType)
			cmds = append(cmds, reloadTokensCmd(m.client, msg.tokenType))
		}
		if next := startNextTokenRenewal(&m); next != nil {
			cmds = append(cmds, next)
		} else if msg.err != nil {
			// If the last token in the queue failed, reloadTokensCmd is not
			// queued, so tokensReloadedMsg will never fire to trigger the
			// data reload. Trigger it here for modules whose tokens succeeded.
			cmds = append(cmds, reloadSuccessfulDataCmds(&m)...)
		}
		return m, tea.Batch(cmds...)

	case tokensReloadedMsg:
		if msg.err == nil {
			m.applyCredentialUserName()
		}
		if m.renewalBatch && m.batchReadyProvider != "" {
			provider := m.batchReadyProvider
			m.batchReadyProvider = ""
			if msg.err != nil {
				m.tokenRenewErr = msg.err.Error()
				return m, abortBatchStream(&m, msg.err)
			}
			if credentials := m.client.Credentials(); credentials.Generation < m.batchGeneration {
				err := fmt.Errorf("credential generation regressed: have %d, announced %d", credentials.Generation, m.batchGeneration)
				m.tokenRenewErr = err.Error()
				return m, abortBatchStream(&m, err)
			}
			if provider != "edu" {
				m.setCapability(provider, CapabilityReady)
				m.tokenRenewFailures = removeString(m.tokenRenewFailures, provider)
			}
			delete(m.renewalFailureGeneration, provider)
			if !m.hasInteractionBlockFor("") {
				m.interactionEngine = ""
			}
			m.refreshSilentRenewalStatus()
			cmds := reloadProviderDataCmds(&m, provider)
			if renewal := scheduleNextRenewal(&m, time.Now()); renewal != nil {
				cmds = append(cmds, renewal)
			}
			cmds = append(cmds, readBatchEventCmd(&m))
			return m, tea.Batch(cmds...)
		}
		var cmds []tea.Cmd
		if msg.err != nil {
			m.tokenRenewErr = msg.err.Error()
			key := renewalAttemptKey(msg.tokenType, m.credentialGeneration())
			if isRetryableRenewalError(msg.err) {
				if m.renewalRetryable == nil {
					m.renewalRetryable = make(map[string]bool)
				}
				m.renewalRetryable[key] = true
			}
			if m.renewalFailureGeneration == nil {
				m.renewalFailureGeneration = make(map[string]uint64)
			}
			m.renewalFailureGeneration[msg.tokenType] = m.credentialGeneration()
			if !containsString(m.tokenRenewFailures, msg.tokenType) {
				m.tokenRenewFailures = append(m.tokenRenewFailures, msg.tokenType)
			}
			if msg.tokenType == "edu" {
				m.eduRenewalPending = false
				m.assignLoaded = true
				m.assignErr = fmt.Errorf("Cannot reload renewed EDU token: %w", msg.err)
			}
		} else {
			delete(m.renewalFailureGeneration, msg.tokenType)
			if msg.tokenType != "edu" {
				m.tokenRenewFailures = removeString(m.tokenRenewFailures, msg.tokenType)
			} else {
				cmds = append(cmds, loadAssignmentsCmd(m.client, true, m.assignGeneration))
			}
		}
		// The renewal queue is drained and nothing is renewing: the fresh
		// tokens are already applied to the client, so reload successful data now.
		// This recovers startup loads that failed with expired tokens.
		if !m.tokenRenewing && len(m.tokenRenewalQueue) == 0 {
			cmds = append(cmds, reloadSuccessfulDataCmds(&m)...)
		}
		if renewal := scheduleNextRenewal(&m, time.Now()); renewal != nil {
			cmds = append(cmds, renewal)
		}
		return m, tea.Batch(cmds...)

	case teamsErrMsg:
		m.setCapabilityError(CapabilityGraph, msg.err)
		m.loading = false
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, CapabilityGraph)
		}
		return m, nil

	case channelsErrMsg:
		m.setCapabilityError(CapabilityGraph, msg.err)
		if len(m.teams) > 0 && m.selectedTeam < len(m.teams) && msg.teamID == m.teams[m.selectedTeam].ID {
			m.channelErr = msg.err
			m.channels = nil
			m.messages = nil
			m.loading = false
		}
		return m, nil

	case messagesErrMsg:
		m.setCapabilityError(CapabilityWeb, msg.err)
		var chatsvcErr *graph.ChatSvcError
		if m.selfID != "" && msg.conversationID == m.prefs.SelfChatIDs[m.selfID] && errors.As(msg.err, &chatsvcErr) && chatsvcErr.StatusCode == 404 {
			// Direct access to personal notes failed with 404.
			// The MRI probably changed or the cache is stale.
			// 1. Clear the cache
			delete(m.prefs.SelfChatIDs, m.selfID)
			savePrefs(m.prefs)

			// 2. Show a message in the UI
			m.viewport.SetContent("Chat identifier expired. Auto-repairing access...")

			// 3. Re-trigger discovery forcing network (passing empty string)
			return m, discoverSelfChatCmd(m.client, m.selfID, "")
		}

		// Partial load: if there are messages before the failure, show them with a warning
		if len(msg.partialMsgs) > 0 {
			m.messages = msg.partialMsgs
			m.loading = false
			if m.viewMode == ModeFiles {
				m.files = teams.AggregateChatAttachments(m.messages)
				m.dmFilesConvID = m.loadedConvID
				m.selectedFile = 0
				m.selectedFiles = make(map[int]bool)
				m.viewport.SetContent(renderFilesContent(&m) + "\n\n(partial load due to network error)")
			} else {
				var partial string
				msgsToRender := m.messages
				if m.searchQuery != "" {
					msgsToRender = m.filterMessages(m.messages, m.searchQuery)
				}
				if m.workspace == WorkspaceDMs {
					partial = formatMessagesDM(msgsToRender, m.viewport.Width, m.userName, m.selfID, m.messageCursor, m.cursorMode, m.activeSearchCursor())
				} else {
					partial = formatMessagesWithCursor(msgsToRender, m.viewport.Width, m.messageCursor, m.cursorMode, m.activeSearchCursor())
				}
				m.viewport.SetContent(partial + "\n\n(partial load due to network error)")
			}
			return m, nil
		}

		if is401(msg.err) {
			return m, queueTokenRenewal(&m, detectExpiredToken(msg.err))
		} else {
			m.viewport.SetContent(fmt.Sprintf("Error loading messages: %v", msg.err))
		}
		m.loading = false
		return m, nil

	case messageSentMsg:
		m.failedDraft = nil
		// Message sent successfully. Reload messages for the channel/chat
		m.messagesBackwardLink = ""
		m.loadingMore = false
		m.forceScrollBottom = true
		return m, loadMessagesCmd(m.client, "", m.activeConversationID(), 200)

	case messageSendErrMsg:
		m.restoreFailedDraft()
		warning := ""
		if mutationResultUncertain(msg.err) {
			warning = " Result may be uncertain; verify before manually retrying."
		}
		m.viewport.SetContent(fmt.Sprintf("Error sending message: %v.%s\nDraft restored; press Enter to retry manually.", msg.err, warning))
		m.loading = false
		return m, nil

	case threadReplySentMsg:
		m.failedDraft = nil
		m.isReplyTyping = false
		m.input.Reset()
		// Reload messages to get the new reply
		m.messagesBackwardLink = ""
		m.loadingMore = false
		m.forceScrollBottom = true
		return m, loadMessagesCmd(m.client, "", m.activeConversationID(), 200)

	case threadReplySendErrMsg:
		if m.failedDraft == nil {
			m.failedDraft = &messageDraft{text: m.input.Value(), replyParentID: m.threadParentID, threadReply: true}
		}
		m.restoreFailedDraft()
		m.isReplyTyping = true
		warning := ""
		if mutationResultUncertain(msg.err) {
			warning = " Result may be uncertain; verify before manually retrying."
		}
		m.threadViewport.SetContent(fmt.Sprintf("Error sending reply: %v.%s\nDraft restored; press Enter to retry manually.", msg.err, warning))
		return m, nil

	case shiftEnterSupportedMsg:
		m.shiftEnter = true
		m.input.Placeholder = composerPlaceholder("Shift+Enter")
		return m, nil

	case editImageMsg:
		if !m.showEditPopup || msg.messageID != m.editMessageID || m.editNewImage == nil {
			return m, nil
		}
		if msg.err != nil {
			m.editNewImage = nil
			m.editErr = "Clipboard image error: " + msg.err.Error()
			return m, nil
		}
		m.editNewImage = &PendingImage{Data: msg.data, ContentType: "image/png"}
		return m, nil

	case editMessageMsg:
		m.editSaving = false
		if msg.err != nil {
			// Keep the popup open so the text and image are not lost.
			m.editErr = msg.err.Error()
			return m, nil
		}
		m.showEditPopup = false
		m.editInput.Reset()
		m.editNewImage = nil
		m.messagesBackwardLink = ""
		m.loadingMore = false
		return m, loadMessagesCmd(m.client, "", m.activeConversationID(), 200)

	case deleteMessageMsg:
		m.showDeleteMsgPopup = false
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, clearStatusAfter(m.downloadStatusID)
		}
		m.messagesBackwardLink = ""
		m.loadingMore = false
		return m, loadMessagesCmd(m.client, "", m.activeConversationID(), 200)

	case addReactionMsg:
		m.reactionPending = false
		teamID := ""
		if m.workspace == WorkspaceTeams && len(m.teams) > 0 {
			teamID = m.teams[m.selectedTeam].ID
		}
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, tea.Batch(
				loadMessagesCmd(m.client, teamID, m.activeConversationID(), 200),
				clearStatusAfter(m.downloadStatusID),
			)
		}
		return m, loadMessagesCmd(m.client, teamID, m.activeConversationID(), 200)

	case removeReactionMsg:
		m.reactionPending = false
		teamID := ""
		if m.workspace == WorkspaceTeams && len(m.teams) > 0 {
			teamID = m.teams[m.selectedTeam].ID
		}
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, tea.Batch(
				loadMessagesCmd(m.client, teamID, m.activeConversationID(), 200),
				clearStatusAfter(m.downloadStatusID),
			)
		}
		return m, loadMessagesCmd(m.client, teamID, m.activeConversationID(), 200)

	case reactionsLoadedMsg:
		m.loading = false
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, clearStatusAfter(m.downloadStatusID)
		}
		for i, message := range m.messages {
			if message.ID == msg.messageID {
				// Reset all first, then apply fresh state
				for j := range m.messages[i].Reactions {
					m.messages[i].Reactions[j].UserReacted = false
				}
				for j, r := range m.messages[i].Reactions {
					if msg.reactions[r.Key] {
						m.messages[i].Reactions[j].UserReacted = true
					}
				}
				break
			}
		}
		m.showReactionPicker = true
		m.reactionCursor = 0
		return m, nil

	case loadMoreMessagesMsg:
		m.loadingMore = false
		if msg.err != nil {
			return m, nil
		}
		// Prepend older messages (append them because index 0 is newest)
		m.messages = append(m.messages, msg.messages...)
		m.messagesBackwardLink = msg.backwardLink

		// Re-render preserving scroll position
		yBefore := m.viewport.YOffset
		var content string
		if m.workspace == WorkspaceDMs {
			content = formatMessagesDM(m.messages, m.viewport.Width, m.userName, m.selfID, m.messageCursor, m.cursorMode, m.activeSearchCursor())
		} else {
			content = formatMessagesWithCursor(m.messages, m.viewport.Width, m.messageCursor, m.cursorMode, m.activeSearchCursor())
		}
		m.viewport.SetContent(content)
		m.viewport.SetYOffset(yBefore)
		return m, nil

	case filesErrMsg:
		m.viewport.SetContent(fmt.Sprintf("Error loading files: %v", msg.err))
		m.loading = false
		m.filesRefreshing = false
		return m, nil

	case filesRefreshErrMsg:
		// Background refresh failed: keep the current list, just retry later.
		m.filesRefreshing = false
		return m, nil

	case channelRootMsg:
		if m.selectedChan >= len(m.channels) || m.channels[m.selectedChan].ID != msg.channelID {
			return m, nil
		}
		if msg.err != nil {
			m.err = msg.err
			m.loading = false
			return m, nil
		}
		// The channel root is represented by the header; only real subfolders belong in the stack.
		m.folderStack = nil
		m.currentFilesRoot = msg.node
		m.currentFilesDriveID = msg.node.DriveID
		// Check cache for root
		cacheKey := "root:" + m.channels[m.selectedChan].ID
		if cached, ok := m.folderCache[cacheKey]; ok {
			m.files = cached
			m.selectedFile = 0
			m.selectedFiles = make(map[int]bool)
			m.loading = false
			m.viewport.SetContent(renderFilesContent(&m))
			m.viewport.GotoTop()
		} else {
			ch := m.channels[m.selectedChan]
			isPrivate := strings.EqualFold(ch.MembershipType, "private")
			cmds = append(cmds, loadFilesCmd(m.client, m.teams[m.selectedTeam].ID, ch.ID, ch.DisplayName, isPrivate, msg.node))
		}
		return m, tea.Batch(cmds...)

	case filesMsg:
		return m.handleFilesMsg(msg)

	case teamsMsg:
		m.setCapability(CapabilityGraph, CapabilityReady)
		return m.handleTeamsMsg(msg)

	case channelsMsg:
		return m.handleChannelsMsg(msg)

	case meMsg:
		m.selfID = msg.id
		m.client.SelfID = msg.id
		var cmds []tea.Cmd
		// Presence is keyed by user ID: once the profile is known, poll it
		// immediately instead of waiting for the next presence tick.
		if msg.id != "" {
			cmds = append(cmds, pollPresenceCmd(m.client, []string{msg.id}))
		}
		for _, ch := range m.chats {
			cmds = append(cmds, checkUnreadCmd(m.client, ch))
		}
		return m, tea.Batch(cmds...)

	case meErrMsg:
		m.setCapabilityError(CapabilityGraph, msg.err)
		// Don't block the app: without selfID, 1:1 chats will simply
		// show all participants instead of excluding me.
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, CapabilityGraph)
		}
		return m, nil

	case chatsErrMsg:
		// Chat loading is a recoverable network operation. Keep the TUI alive,
		// preserve any chats already loaded, and let the next poll retry it.
		m.chatErr = msg.err
		m.setCapabilityError(CapabilityGraph, msg.err)
		if is401(msg.err) {
			// GetChats uses the Graph credential, so a 401 here renews Graph.
			cmd := queueTokenRenewal(&m, CapabilityGraph)
			m.loading = false
			return m, cmd
		}
		m.loading = false
		return m, nil
	case chatsMsg:
		m.setCapability(CapabilityGraph, CapabilityReady)
		return m.handleChatsMsg(msg)

	case selfChatDiscoveredMsg:
		// If it was just discovered via brute-force, save it to disk
		if msg.newlyDiscovered {
			m.prefs.SelfChatIDs[m.selfID] = msg.id
			savePrefs(m.prefs)
		}

		// Check if the synthetic chat already exists in the list
		found := false
		for i, ch := range m.chats {
			if ch.Topic == "Personal notes (You)" {
				oldID := ch.ID
				m.chats[i].ID = msg.id // Hot update
				found = true

				// If the user was trying to read this chat and it failed, auto-recover
				if m.loadedConvID == oldID {
					m.loadedConvID = msg.id
					m.loading = true
					m.messagesBackwardLink = ""
					m.loadingMore = false
					m.forceScrollBottom = true
					return m, loadMessagesCmd(m.client, "", msg.id, 200)
				}
				break
			}
		}

		// If it didn't exist (first load), insert it at the beginning
		if !found {
			selfChat := graph.Chat{
				ID:       msg.id,
				Topic:    "Personal notes (You)",
				ChatType: "oneOnOne",
			}
			m.chats = append([]graph.Chat{selfChat}, m.chats...)
			if m.selectedChat > 0 {
				m.selectedChat++ // Keep the visual selection where it was
			}
		}
		return m, nil

	case messagesMsg:
		m.setCapability(CapabilityWeb, CapabilityReady)
		return m.handleMessagesMsg(msg)

	case tickMsg:
		return m.handleTickMsg(msg)

	case presenceTickMsg:
		return m.handlePresenceMsg(msg)

	case presenceTickResultMsg:
		return m.handlePresenceResultMsg(msg)

	case unreadSweepMsg:
		var cmds []tea.Cmd
		if m.selfID != "" && len(m.chats) > 0 {
			cmds = append(cmds, unreadSweepWaveCmd(m.client, m.chats))
		}
		cmds = append(cmds, unreadSweepCmd())
		return m, tea.Batch(cmds...)

	case unreadSweepWaveMsg:
		return m, unreadSweepWaveCmd(m.client, msg.chats)

	case filesRefreshMsg:
		var cmds []tea.Cmd
		// Auto-refresh the drive files so uploads by teammates show up without
		// a restart. DM files come from messages and are already covered by the
		// 3s poll, so only Teams drive folders need this.
		if m.viewMode == ModeFiles &&
			m.workspace == WorkspaceTeams &&
			!m.filesRefreshing &&
			!m.confirmingDownload && !m.previewing &&
			!m.showDeleteFilePopup && !m.showCreateFolderPopup &&
			len(m.teams) > 0 && m.selectedChan < len(m.channels) {
			m.filesRefreshing = true
			teamID := m.teams[m.selectedTeam].ID
			if len(m.folderStack) > 0 {
				node := m.folderStack[len(m.folderStack)-1]
				cmds = append(cmds, refreshFolderCmd(m.client, teamID, node))
			} else {
				ch := m.channels[m.selectedChan]
				isPrivate := strings.EqualFold(ch.MembershipType, "private")
				cmds = append(cmds, refreshFilesCmd(m.client, teamID, ch.ID, ch.DisplayName, isPrivate, m.currentFilesRoot))
			}
			// Re-arm the ticker only while the files view is active, so the
			// refresh loop dies as soon as the user leaves Files.
			cmds = append(cmds, filesRefreshTickCmd())
		}
		return m, tea.Batch(cmds...)

	case notificationsMsg:
		m.setCapability(CapabilityNotif, CapabilityReady)
		return m.handleNotificationsMsg(msg)

	case pollNotificationsMsg:
		if msg.err != nil {
			m.setCapabilityError(CapabilityNotif, msg.err)
		} else {
			m.setCapability(CapabilityNotif, CapabilityReady)
		}
		return m.handlePollNotificationsMsg(msg)

	case notificationsErrMsg:
		m.setCapabilityError(CapabilityNotif, msg.err)
		m.notificationsRefreshing = false
		if is401(msg.err) {
			cmd := queueTokenRenewal(&m, "notif")
			m.notifLoaded = true
			return m, cmd
		} else {
			m.notifErr = msg.err
		}
		m.notifLoaded = true
		return m, nil

	case assignmentsMsg:
		if msg.generation != m.assignGeneration || (m.eduRenewalPending && !msg.afterRenewal) {
			return m, nil
		}
		m.setCapability(CapabilityEDU, CapabilityReady)
		m.assignments = msg.items
		m.assignLoaded = true
		m.assignErr = nil
		if msg.afterRenewal {
			m.eduRenewalPending = false
			m.tokenRenewFailures = removeString(m.tokenRenewFailures, "edu")
			if len(m.tokenRenewFailures) == 0 {
				m.tokenRenewErr = ""
			}
			if !m.hasInteractionBlockFor("") {
				m.interactionEngine = ""
			}
			m.refreshSilentRenewalStatus()
		}
		return m, nil

	case assignmentsErrMsg:
		if msg.generation != m.assignGeneration || (m.eduRenewalPending && !msg.afterRenewal) {
			return m, nil
		}
		m.setCapabilityError(CapabilityEDU, msg.err)
		m.assignErr = msg.err
		m.assignLoaded = true
		if msg.afterRenewal {
			// A helper exit code is not proof that Assignments accepts EDU.
			// Preserve the actual API failure and stop an endless renew loop.
			m.eduRenewalPending = false
			m.tokenRenewErr = msg.err.Error()
			if !containsString(m.tokenRenewFailures, "edu") {
				m.tokenRenewFailures = append(m.tokenRenewFailures, "edu")
			}
			m.refreshSilentRenewalStatus()
			return m, nil
		}
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, "edu")
		}
		return m, nil

	case assignmentDetailMsg:
		if msg.err == nil {
			for i, a := range m.assignments {
				if a.ID == msg.assignmentID {
					if msg.refFiles != nil {
						m.assignments[i].RefFiles = msg.refFiles
					}
					if msg.myFiles != nil {
						m.assignments[i].MyFiles = msg.myFiles
					}
					m.assignments[i].ResourcesFolderUrl = msg.resourcesFolderUrl
					break
				}
			}
		}
		return m, nil

	case navigateToThreadMsg:
		if msg.requestID != m.navRequestID {
			return m, nil // superseded by a newer navigation; discard
		}
		m.resetSearchState()
		m.pendingThreadOpenID = msg.rootMsgID
		for _, ch := range msg.channels {
			m.channelToTeam[ch.ID] = msg.teamID
		}
		for i, t := range m.teams {
			if t.ID == msg.teamID {
				m.selectedTeam = i
				break
			}
		}
		m.channels = msg.channels
		m.workspace = WorkspaceTeams
		m.focusLeft = false
		m.viewMode = ModeChat
		m.loadedConvID = msg.threadID
		m.loading = true
		for i, ch := range msg.channels {
			if ch.ID == msg.threadID {
				m.selectedChan = i
				break
			}
		}
		m.messagesBackwardLink = ""
		m.loadingMore = false
		m.forceScrollBottom = true
		return m, loadMessagesCmd(m.client, msg.teamID, msg.threadID, 200)

	case navigateToChatMsg:
		if msg.requestID != m.navRequestID {
			return m, nil // superseded by a newer navigation; discard
		}
		m.resetSearchState()
		m.pendingThreadOpenID = msg.rootMsgID
		m.chats = msg.chats
		for i, c := range msg.chats {
			if c.ID == msg.chatID {
				m.selectedChat = i
				break
			}
		}
		m.workspace = WorkspaceDMs
		m.focusLeft = false
		m.viewMode = ModeChat
		m.loadedConvID = msg.chatID
		m.loading = true
		m.messagesBackwardLink = ""
		m.loadingMore = false
		m.forceScrollBottom = true
		return m, loadMessagesCmd(m.client, "", msg.chatID, 200)

	case setPresenceMsg:
		if msg.err != nil {
			m.presenceError = msg.err.Error()
		} else {
			m.presenceError = ""
		}
		// Refresh own presence immediately
		if m.selfID != "" {
			cmds = append(cmds, pollPresenceCmd(m.client, []string{m.selfID}))
		}
		return m, tea.Batch(cmds...)

	case downloadDoneMsg:
		m.downloading = false
		m.downloadStatus = formatDownloadResults(msg.results)
		m.downloadStatusID++
		if m.viewMode == ModeFiles {
			m.viewport.SetContent(renderFilesContent(&m))
			m.viewport.GotoBottom()
		}
		return m, clearStatusAfter(m.downloadStatusID)

	case clearDownloadStatusMsg:
		if msg.id == m.downloadStatusID {
			m.downloadStatus = ""
			if m.viewMode == ModeFiles && !m.previewing {
				m.viewport.SetContent(renderFilesContent(&m))
				ensureSelectedFileVisible(&m)
			} else if m.viewMode == ModeInfo && m.channelInfo != nil {
				m.viewport.SetContent(renderInfoContent(&m))
			}
		}
		return m, nil

	case pollChatsMsg:
		return m.handlePollChatsMsg(msg)

	case markNotifReadMsg:
		// silent — local state already updated optimistically
		return m, nil

	case searchUsersMsg:
		m.newDMResults = msg.results
		m.newDMCursor = 0
		m.newDMErr = ""
		return m, nil

	case searchUsersErrMsg:
		if is401(msg.err) {
			return m, queueTokenRenewal(&m, detectExpiredToken(msg.err))
		} else {
			m.newDMErr = msg.err.Error()
		}
		return m, nil

	case createDMMsg:
		for i, ch := range m.chats {
			if ch.ID == msg.chat.ID {
				m.selectedChat = i
				m.loadedConvID = ch.ID
				m.focusLeft = false
				m.recalculateViewportHeight()
				m.viewMode = ModeChat
				m.loading = true
				m.messagesBackwardLink = ""
				m.loadingMore = false
				m.forceScrollBottom = true
				return m, loadMessagesCmd(m.client, "", ch.ID, 200)
			}
		}
		m.chats = append([]graph.Chat{msg.chat}, m.chats...)
		m.selectedChat = 0
		m.loadedConvID = msg.chat.ID
		m.focusLeft = false
		m.recalculateViewportHeight()
		m.viewMode = ModeChat
		m.loading = true
		m.messagesBackwardLink = ""
		m.loadingMore = false
		m.forceScrollBottom = true
		return m, loadMessagesCmd(m.client, "", msg.chat.ID, 200)

	case createDMErrMsg:
		m.newDMErr = msg.err.Error()
		m.showNewDMPopup = true
		return m, nil

	case assignmentUploadDoneMsg:
		if msg.err != nil {
			m.downloadStatus = "✗ Upload failed: " + msg.err.Error()
		} else {
			m.downloadStatus = "✓ " + msg.fileName + " uploaded"
			return m, loadAssignmentDetailCmd(m.client,
				m.assignments[m.selectedAssign].ClassID,
				m.assignments[m.selectedAssign].ID)
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case assignmentSubmitDoneMsg:
		if msg.err != nil {
			m.downloadStatus = "✗ Submit failed: " + msg.err.Error()
		} else {
			m.downloadStatus = "✓ Assignment submitted"
			for i, a := range m.assignments {
				if a.ID == msg.assignmentID {
					m.assignments[i].SubmissionStatus = "submitted"
					m.assignments[i].IsCompleted = true
					break
				}
			}
			m.focusLeft = true // Go back to list to avoid showing the wrong assignment
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case assignmentUndoSubmitDoneMsg:
		if msg.err != nil {
			m.downloadStatus = "✗ Undo turn in failed: " + msg.err.Error()
		} else {
			m.downloadStatus = "✓ Submission reverted"
			for i, a := range m.assignments {
				if a.ID == msg.assignmentID {
					m.assignments[i].SubmissionStatus = "working"
					m.assignments[i].IsCompleted = false
					break
				}
			}
			m.focusLeft = true // Go back to list
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case assignmentRemoveResourceDoneMsg:
		if msg.err != nil {
			m.downloadStatus = "✗ Remove failed: " + msg.err.Error()
		} else {
			m.downloadStatus = "✓ " + msg.fileName + " removed"

			return m, loadAssignmentDetailCmd(m.client,
				m.assignments[m.selectedAssign].ClassID,
				m.assignments[m.selectedAssign].ID)
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case uploadDoneMsg:
		m.uploading = false
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ Upload failed: %v", msg.err)
		} else {
			m.downloadStatus = fmt.Sprintf("✓ Uploaded: %s", msg.item.Name)
			if m.workspace == WorkspaceDMs && msg.item.WebUrl != "" {
				m.downloadStatusID++
				return m, tea.Batch(
					sendMessageCmd(m.client, m.activeConversationID(), fmt.Sprintf("📎 [%s](%s)", msg.item.Name, msg.item.WebUrl), nil, nil),
					clearStatusAfter(m.downloadStatusID),
				)
			}
			if m.workspace == WorkspaceTeams && m.viewMode == ModeFiles {
				m.downloadStatusID++
				delete(m.folderCache, "root:"+m.channels[m.selectedChan].ID)
				if len(m.folderStack) == 0 {
					return m, nil
				}
				return m, tea.Batch(
					reloadCurrentFolderCmd(m.client, m.teams[m.selectedTeam].ID, m.folderStack[len(m.folderStack)-1]),
					clearStatusAfter(m.downloadStatusID),
				)
			}
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case createFolderDoneMsg:
		m.files = append([]graph.DriveItem{msg.item}, m.files...)
		m.downloadStatus = fmt.Sprintf("✓ Folder \"%s\" created.", msg.item.Name)
		m.downloadStatusID++
		m.viewport.SetContent(renderFilesContent(&m))
		return m, clearStatusAfter(m.downloadStatusID)

	case deleteFileDoneMsg:
		name := ""
		if m.selectedFile < len(m.files) {
			name = m.files[m.selectedFile].Name
			m.files = append(m.files[:m.selectedFile], m.files[m.selectedFile+1:]...)
		}
		if m.selectedFile >= len(m.files) && m.selectedFile > 0 {
			m.selectedFile--
		}
		m.downloadStatus = fmt.Sprintf("✓ \"%s\" deleted.", name)
		m.downloadStatusID++
		// Invalidate root cache and reload from server to confirm
		delete(m.folderCache, "root:"+m.channels[m.selectedChan].ID)
		if len(m.folderStack) == 0 {
			return m, nil
		}
		return m, tea.Batch(
			reloadCurrentFolderCmd(m.client, m.teams[m.selectedTeam].ID, m.folderStack[len(m.folderStack)-1]),
			clearStatusAfter(m.downloadStatusID),
		)

	case createTeamMsg:
		if msg.err != nil {
			m.teamCreating = false
			m.createTeamErr = msg.err.Error()
		}
		return m, reloadTeamsAfterDelayCmd()

	case reloadTeamsAfterCreateMsg:
		m.teamCreating = false
		return m, loadTeamsCmd(m.client)

	case createChannelMsg:
		if msg.err != nil {
			m.createChannelErr = msg.err.Error()
			m.showCreateChannelPopup = false
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			m.viewport.SetContent(fmt.Sprintf("Error creating channel: %v", msg.err))
			return m, clearStatusAfter(m.downloadStatusID)
		}
		return m, loadChannelsCmd(m.client, m.teams[m.selectedTeam].ID)

	case deleteChannelMsg:
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, clearStatusAfter(m.downloadStatusID)
		}
		m.downloadStatus = "✓ Channel deleted"
		m.downloadStatusID++
		return m, tea.Batch(
			reloadChannelsAfterDelayCmd(),
			clearStatusAfter(m.downloadStatusID),
		)

	case deleteTeamMsg:
		if msg.err != nil {
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
			m.downloadStatusID++
			return m, clearStatusAfter(m.downloadStatusID)
		}
		m.downloadStatus = "✓ Team deleted"
		m.downloadStatusID++
		return m, tea.Batch(
			reloadTeamsAfterShortDelayCmd(),
			clearStatusAfter(m.downloadStatusID),
		)

	case teamInfoMsg:
		m.teamInfo = msg.team
		m.showTeamInfo = true
		return m, nil

	case teamInfoErrMsg:
		m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case channelInfoMsg:
		m.channelInfo = msg.channel
		if m.viewMode == ModeInfo {
			m.viewport.SetContent(renderInfoContent(&m))
			m.viewport.GotoTop()
		}
		return m, nil

	case channelInfoErrMsg:
		m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case channelMembersMsg:
		m.channelMembers = msg.members
		if m.viewMode == ModeInfo {
			m.viewport.SetContent(renderInfoContent(&m))
			m.viewport.GotoTop()
		}
		return m, nil

	case channelMembersErrMsg:
		// silently ignore
		return m, nil

	case teamMembersMsg:
		m.teamMembers = msg.members
		m.membersLoading = false
		if m.showAddChannelMemberPopup {
			excluded := make(map[string]bool)
			for _, cm := range m.channelMembers {
				excluded[cm.ID] = true
			}
			var available []graph.TeamMember
			for _, tm := range msg.members {
				if !excluded[tm.ID] {
					available = append(available, tm)
				}
			}
			m.addChannelMemberResults = available
			return m, nil
		}
		if m.membersLoadSilent {
			m.membersLoadSilent = false
			return m, nil
		}
		m.showMembersPopup = true
		return m, nil

	case teamMembersErrMsg:
		m.membersLoading = false
		m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case addMemberMsg:
		if msg.err != nil {
			m.addMemberErr = msg.err.Error()
		} else {
			m.showAddMemberPopup = false
			m.addMemberInput.Reset()
			m.newDMResults = nil
			m.addMemberErr = ""
			m.downloadStatus = "✓ Member added"
			m.downloadStatusID++
			m.membersLoading = true
			return m, tea.Batch(
				loadTeamMembersCmd(m.client, m.teams[m.selectedTeam].ID),
				clearStatusAfter(m.downloadStatusID),
			)
		}
		return m, nil

	case removeMemberMsg:
		m.showRemoveMemberPopup = false
		if msg.err != nil {
			if is401(msg.err) {
				return m, func() tea.Msg { return errMsg{err: msg.err} }
			}
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		} else {
			m.downloadStatus = "✓ Member removed"
			m.showMembersPopup = false
			return m, tea.Batch(
				loadTeamMembersCmd(m.client, m.teams[m.selectedTeam].ID),
				clearStatusAfter(m.downloadStatusID),
			)
		}
		m.downloadStatusID++
		return m, clearStatusAfter(m.downloadStatusID)

	case addChannelMemberMsg:
		m.showAddChannelMemberPopup = false
		m.addChannelMemberInput.Reset()
		m.addChannelMemberResults = nil
		if msg.err != nil {
			if is401(msg.err) {
				return m, func() tea.Msg { return errMsg{err: msg.err} }
			}
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		} else {
			m.downloadStatus = "✓ Member added to channel"
			// Optimistically append the member so it renders instantly
			msg.member.Role = "Member"
			m.channelMembers = append(m.channelMembers, msg.member)
			m.downloadStatusID++
			if m.viewMode == ModeInfo {
				m.viewport.SetContent(renderInfoContent(&m))
			}
			return m, clearStatusAfter(m.downloadStatusID)
		}
		m.downloadStatusID++
		if m.viewMode == ModeInfo {
			m.viewport.SetContent(renderInfoContent(&m))
		}
		return m, clearStatusAfter(m.downloadStatusID)

	case removeChannelMemberMsg:
		m.showRemoveChannelMemberPopup = false
		if msg.err != nil {
			if is401(msg.err) {
				return m, func() tea.Msg { return errMsg{err: msg.err} }
			}
			m.downloadStatus = fmt.Sprintf("✗ %v", msg.err)
		} else {
			m.downloadStatus = "✓ Member removed from channel"
			// Optimistic update
			var updated []graph.TeamMember
			for _, cm := range m.channelMembers {
				if cm.ID != msg.userID {
					updated = append(updated, cm)
				}
			}
			m.channelMembers = updated
		}
		m.downloadStatusID++
		if m.viewMode == ModeInfo {
			m.viewport.SetContent(renderInfoContent(&m))
		}
		return m, clearStatusAfter(m.downloadStatusID)

	case updateChannelMemberRoleMsg:
		m.showChangeChannelRolePopup = false
		if msg.err != nil {
			if is401(msg.err) {
				return m, func() tea.Msg { return errMsg{err: msg.err} }
			}
			m.channelRoleErr = msg.err.Error()
		} else {
			m.channelRoleErr = ""
			for i := range m.channelMembers {
				if m.channelMembers[i].ID == msg.userID {
					m.channelMembers[i].Role = msg.role
					break
				}
			}
			m.downloadStatus = fmt.Sprintf("✓ Role updated to %s", msg.role)
			m.downloadStatusID++
		}
		if m.viewMode == ModeInfo {
			m.viewport.SetContent(renderInfoContent(&m))
		}
		if msg.err == nil {
			return m, clearStatusAfter(m.downloadStatusID)
		}
		return m, nil

	case delayedReloadChannelsMsg:
		return m, loadChannelsCmd(m.client, m.teams[m.selectedTeam].ID)

	case delayedReloadTeamsMsg:
		return m, loadTeamsCmd(m.client)

	case directorypicker.SelectedMsg:
		m.showDirPicker = false
		if msg.Path == "" {
			return m, nil
		}
		if m.pickerPurpose == "download" {
			m.prefs.DownloadDir = msg.Path
			savePrefs(m.prefs)
			m.confirmingDownload = true
		} else if m.pickerPurpose == "assignment_upload" {
			info, err := os.Stat(msg.Path)
			if err != nil || info.IsDir() {
				m.downloadStatus = "✗ Please select a file, not a folder"
				m.downloadStatusID++
				return m, clearStatusAfter(m.downloadStatusID)
			}
			return m, uploadAssignmentFileCmd(m.client, m.assignments[m.selectedAssign], msg.Path)
		} else if m.pickerPurpose == "upload" {
			info, err := os.Stat(msg.Path)
			if err != nil || info.IsDir() {
				m.downloadStatus = "✗ Please select a file, not a folder"
				m.downloadStatusID++
				return m, clearStatusAfter(m.downloadStatusID)
			}
			m.uploading = true
			isDM := m.workspace == WorkspaceDMs
			if !isDM && len(m.channels) > 0 {
				teamID := m.teams[m.selectedTeam].ID
				if len(m.folderStack) > 0 {
					folderID := m.folderStack[len(m.folderStack)-1].ID
					return m, uploadFileToFolderCmd(m.client, teamID, folderID, msg.Path)
				}
				// fallback — shouldn't happen with Option B
				channelName := m.channels[m.selectedChan].DisplayName
				return m, uploadFileCmd(m.client, teamID, channelName, msg.Path, false)
			}
			return m, uploadFileCmd(m.client, "", "", msg.Path, true)
		}
		return m, nil

	case directorypicker.CancelledMsg:
		m.showDirPicker = false
		return m, nil

	case markAsReadMsg:
		return m, nil

	case tea.MouseMsg:
		if msg.X < (m.width-5)/3 {
			// Left panel: use wheel to navigate the list
			if msg.Type == tea.MouseWheelUp {
				return m.Update(tea.KeyMsg{Type: tea.KeyUp})
			} else if msg.Type == tea.MouseWheelDown {
				return m.Update(tea.KeyMsg{Type: tea.KeyDown})
			} else if msg.Type == tea.MouseLeft {
				m.focusLeft = true
			}
		} else {
			// Right panel: route to the active viewport
			if m.showThread {
				m.threadViewport, cmd = m.threadViewport.Update(msg)
			} else {
				m.viewport, cmd = m.viewport.Update(msg)
			}
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			if m.viewport.AtTop() && m.messagesBackwardLink != "" && !m.loadingMore && m.viewMode == ModeChat && !m.showThread {
				m.loadingMore = true
				cmds = append(cmds, loadMoreMessagesCmd(m.client, m.messagesBackwardLink))
			}
			if msg.Type == tea.MouseLeft {
				m.focusLeft = false
			}
		}
		return m, tea.Batch(cmds...)

	case unreadStatusMsg:
		if m.loadedConvID == msg.chatID && m.viewMode == ModeChat {
			if m.chatUnread[msg.chatID] {
				delete(m.chatUnread, msg.chatID)
				m.ReSortChats()
			}
			return m, nil
		}
		changed := false
		if msg.hasUnread {
			if !m.chatUnread[msg.chatID] {
				m.chatUnread[msg.chatID] = true
				changed = true
			}
		} else {
			if m.chatUnread[msg.chatID] {
				delete(m.chatUnread, msg.chatID)
				changed = true
			}
		}
		if changed {
			m.ReSortChats()
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKeyMsg(msg)
	}

	// Always ensure viewport height is correct for current state
	m.recalculateViewportHeight()

	return m, tea.Batch(cmds...)
}

func markRenewalAttempt(m *Model, provider string, generation uint64) {
	if m.renewalAttempted == nil {
		m.renewalAttempted = make(map[string]bool)
	}
	if m.renewalAttemptGeneration == nil {
		m.renewalAttemptGeneration = make(map[string]uint64)
	}
	m.renewalAttempted[renewalAttemptKey(provider, generation)] = true
	m.renewalAttemptGeneration[provider] = generation
}

func renewalOutcomeGeneration(m *Model, provider string, fallback uint64) uint64 {
	if generation, ok := m.renewalAttemptGeneration[provider]; ok {
		return generation
	}
	return fallback
}

func clearRenewalRetryable(m *Model, provider string, fallback uint64) {
	delete(m.renewalRetryable, renewalAttemptKey(provider, renewalOutcomeGeneration(m, provider, fallback)))
}

func recordBatchRenewalOutcome(m *Model, provider string, fallback uint64, errorCode string) {
	key := renewalAttemptKey(provider, renewalOutcomeGeneration(m, provider, fallback))
	if errorCode != "network_unavailable" {
		delete(m.renewalRetryable, key)
		return
	}
	if m.renewalRetryable == nil {
		m.renewalRetryable = make(map[string]bool)
	}
	m.renewalRetryable[key] = true
}

func isRetryableRenewalError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "network") || strings.Contains(message, "timeout") || strings.Contains(message, "connection")
}

func mutationResultUncertain(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "network") || strings.Contains(message, "timeout") || strings.Contains(message, "connection")
}

func enqueueTokenRenewal(m *Model, tokenType string) {
	if tokenType == "" {
		return
	}
	for _, queued := range m.tokenRenewalQueue {
		if queued == tokenType {
			return
		}
	}
	m.tokenRenewalQueue = append(m.tokenRenewalQueue, tokenType)
}

var startBatchRenewal = authHelperBatch
var startInteractiveAuth = func(m *Model, jobs []string) tea.Cmd {
	return authHelperBatchWithFlags(m, jobs, "--show")
}

func startManualAuthBatch(m *Model, jobs []string, interactive bool) tea.Cmd {
	if m.tokenRenewing || len(jobs) == 0 {
		return nil
	}
	m.tokenRenewErr = ""
	m.tokenRenewalQueue = append([]string(nil), jobs...)
	m.batchJobs = append([]string(nil), jobs...)
	m.tokenRenewing = true
	if interactive {
		m.tokenRenewingType = "login"
	} else {
		m.tokenRenewingType = jobs[0]
	}
	m.tokenRenewalFrame = 0
	if containsString(jobs, "edu") {
		m.assignGeneration++
	}
	// Reset prior attempt/failure guards so an explicit user request always runs.
	m.renewalAttempted = make(map[string]bool)
	m.renewalRetryable = make(map[string]bool)
	m.renewalFailureGeneration = make(map[string]uint64)
	var renewalCmd tea.Cmd
	if interactive {
		renewalCmd = startInteractiveAuth(m, jobs)
	} else {
		renewalCmd = startBatchRenewal(m, jobs)
	}
	cmds := []tea.Cmd{renewalCmd}
	if !m.tokenRenewalSpinnerActive {
		m.tokenRenewalSpinnerActive = true
		cmds = append(cmds, renewalSpinnerTickCmd())
	}
	return tea.Batch(cmds...)
}

func startNextTokenRenewal(m *Model) tea.Cmd {
	if m.tokenRenewing || len(m.tokenRenewalQueue) == 0 {
		return nil
	}
	m.tokenRenewing = true
	m.tokenRenewingType = m.tokenRenewalQueue[0]
	m.tokenRenewalFrame = 0
	if containsString(m.tokenRenewalQueue, "edu") {
		// Assignments responses issued before this renewal are stale.
		m.assignGeneration++
	}
	var renewalCmd tea.Cmd
	if batchEligible(m.tokenRenewalQueue) {
		jobs := append([]string(nil), m.tokenRenewalQueue...)
		m.batchJobs = jobs
		renewalCmd = startBatchRenewal(m, jobs)
	} else {
		renewalCmd = authHelperRenewal(m, m.tokenRenewingType)
	}
	cmds := []tea.Cmd{renewalCmd}
	if !m.tokenRenewalSpinnerActive {
		m.tokenRenewalSpinnerActive = true
		cmds = append(cmds, renewalSpinnerTickCmd())
	}
	return tea.Batch(cmds...)
}

func batchEligible(jobs []string) bool {
	if len(jobs) == 0 {
		return false
	}
	for _, job := range jobs {
		if job == "fabric" || (job != "graph" && job != "web" && job != "notif" && job != "edu") {
			return false
		}
	}
	return true
}

func finishTokenRenewal(m *Model, tokenType string) {
	for i, queued := range m.tokenRenewalQueue {
		if queued == tokenType {
			m.tokenRenewalQueue = append(m.tokenRenewalQueue[:i], m.tokenRenewalQueue[i+1:]...)
			return
		}
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func removeString(values []string, target string) []string {
	var result []string
	for _, v := range values {
		if v != target {
			result = append(result, v)
		}
	}
	return result
}

// applyCredentialUserName refreshes the display name from the current Graph
// credential. The name is read once at startup, so a renewal that replaced an
// unreadable token would otherwise leave the status bar showing "Me" forever.
func (m *Model) applyCredentialUserName() {
	if m.client == nil {
		return
	}
	if name := auth.ParseUserNameFromToken(m.client.Credentials().Graph.Token); name != "" {
		m.userName = name
	}
}

func reloadProviderDataCmds(m *Model, provider string) []tea.Cmd {
	switch provider {
	case "graph":
		return []tea.Cmd{loadTeamsCmd(m.client), loadMeCmd(m.client)}
	case "web":
		return []tea.Cmd{loadChatsCmd(m.client)}
	case "notif":
		return []tea.Cmd{loadNotificationsCmd(m.client)}
	case "edu":
		return []tea.Cmd{loadAssignmentsCmd(m.client, m.eduRenewalPending, m.assignGeneration)}
	}
	return nil
}

func reloadSuccessfulDataCmds(m *Model) []tea.Cmd {
	var cmds []tea.Cmd
	if !containsString(m.tokenRenewFailures, "graph") {
		cmds = append(cmds, loadTeamsCmd(m.client))
		cmds = append(cmds, loadMeCmd(m.client))
	}
	if !containsString(m.tokenRenewFailures, "web") {
		cmds = append(cmds, loadChatsCmd(m.client))
	}
	if !containsString(m.tokenRenewFailures, "notif") {
		cmds = append(cmds, loadNotificationsCmd(m.client))
	}
	if !containsString(m.tokenRenewFailures, "edu") && !m.eduRenewalPending {
		cmds = append(cmds, loadAssignmentsCmd(m.client, false, m.assignGeneration))
	}
	return cmds
}

func formatDownloadResults(results []string) string {
	return strings.Join(results, "\n")
}

func queueTokenRenewal(m *Model, tokenType string) tea.Cmd {
	if tokenType == "" || m.client == nil {
		return nil
	}
	generation := m.credentialGeneration()
	if failedGeneration, ok := m.renewalFailureGeneration[tokenType]; ok && failedGeneration == generation {
		return nil
	}
	if m.renewalAttempted == nil {
		m.renewalAttempted = make(map[string]bool)
	}
	if m.renewalAttempted[renewalAttemptKey(tokenType, generation)] {
		return nil
	}
	markRenewalAttempt(m, tokenType, generation)
	if !m.tokenRenewing && len(m.tokenRenewalQueue) == 0 {
		m.tokenRenewErr = ""
	}
	enqueueTokenRenewal(m, tokenType)
	return startNextTokenRenewal(m)
}
