package ui

import (
	"bufio"
	"strings"
	"time"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/agmonetti/lazyteams/internal/helpers"
	"github.com/agmonetti/lazyteams/internal/ui/components/directorypicker"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type errMsg struct{ err error }

type messageDraft struct {
	text          string
	images        []PendingImage
	replyTo       *graph.Message
	replyParentID string
	threadReply   bool
}

type CapabilityState string

func capabilityStateForError(err error) CapabilityState {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "missing credential"), strings.Contains(message, "missing cookie"):
		return CapabilityMissing
	case strings.Contains(message, "401"), strings.Contains(message, "expired"):
		return CapabilityExpiredOrRevoked
	case strings.Contains(message, "403"), strings.Contains(message, "permission"):
		return CapabilityPermissionDenied
	case strings.Contains(message, "network"), strings.Contains(message, "timeout"), strings.Contains(message, "connection"):
		return CapabilityNetworkUnavailable
	default:
		return CapabilityUnknown
	}
}

func (m *Model) setCapability(capability string, state CapabilityState) {
	if m.capabilities == nil {
		m.capabilities = make(map[string]CapabilityState)
	}
	m.capabilities[capability] = state
}

func (m *Model) setCapabilityError(capability string, err error) {
	if m.capabilities == nil {
		m.capabilities = make(map[string]CapabilityState)
	}
	m.capabilities[capability] = capabilityStateForError(err)
}

const (
	CapabilityReady              CapabilityState = "ready"
	CapabilityMissing            CapabilityState = "missing"
	CapabilityExpiredOrRevoked   CapabilityState = "expired_or_revoked"
	CapabilityInteractionNeeded  CapabilityState = "interaction_required"
	CapabilityPermissionDenied   CapabilityState = "permission_denied"
	CapabilityNetworkUnavailable CapabilityState = "network_unavailable"
	CapabilityNotApplicable      CapabilityState = "not_applicable"
	CapabilityUnknown            CapabilityState = "unknown"
)

const (
	CapabilityGraph  = "graph"
	CapabilityWeb    = "web"
	CapabilityNotif  = "notif"
	CapabilityEDU    = "edu"
	CapabilitySpaces = "spaces"
	CapabilityFabric = "fabric"
)

type PendingImage struct {
	Data        []byte
	ContentType string
}

type clipboardImageLoadedMsg struct {
	Data        []byte
	ContentType string
}

type editImageMsg struct {
	messageID string
	data      []byte
	err       error
}

type clipboardImageErrMsg struct {
	err error
}

type channelsErrMsg struct {
	teamID string
	err    error
}
type messagesErrMsg struct {
	err            error
	conversationID string
	partialMsgs    []graph.Message // messages loaded before the failure
}

type teamsMsg struct {
	teams []graph.Team
}

type teamsErrMsg struct{ err error }

type channelsMsg struct {
	teamID   string
	channels []graph.Channel
}

type messagesMsg struct {
	messages     []graph.Message
	backwardLink string // empty if no more pages
	// conversationID is the channel/chat ID this response was requested for.
	// handleMessagesMsg discards the response when it no longer matches
	// m.loadedConvID, so a late refresh of a conversation the user has since
	// navigated away from can't overwrite the one now on screen.
	conversationID string
}

type notificationsMsg struct {
	items []graph.NotificationItem
}
type notificationsErrMsg struct {
	err error
}
type pollNotificationsMsg struct {
	items []graph.NotificationItem
	err   error
}

type assignmentsMsg struct {
	items        []graph.Assignment
	afterRenewal bool
	generation   uint64
}

type assignmentDetailMsg struct {
	assignmentID       string
	refFiles           []graph.AssignmentFile
	myFiles            []graph.AssignmentFile
	resourcesFolderUrl string
	err                error
}

type assignmentsErrMsg struct {
	err          error
	afterRenewal bool
	generation   uint64
}

type assignmentUploadDoneMsg struct {
	assignmentID string
	fileName     string
	err          error
}

type assignmentSubmitDoneMsg struct {
	assignmentID string
	err          error
}

type assignmentUndoSubmitDoneMsg struct {
	assignmentID string
	err          error
}

type assignmentRemoveResourceDoneMsg struct {
	assignmentID string
	resourceID   string
	fileName     string
	err          error
}

type ViewMode int

const (
	ModeChat ViewMode = iota
	ModeFiles
	ModeInfo
)

type ActivityFilter int

const (
	FilterAll       ActivityFilter = iota
	FilterUnread                   // Not read
	FilterUpcoming                 // Upcoming (due in ≤7 days)
	FilterOverdue                  // Overdue
	FilterCompleted                // Completed/Submitted
)

type NotifFilter int

const (
	NotifFilterAll NotifFilter = iota
	NotifFilterUnread
	NotifFilterMentions    // activityType == "mention"
	NotifFilterTagMentions // activityType == "tagMention"
)

type Workspace int

const (
	WorkspaceTeams Workspace = iota
	WorkspaceDMs
	WorkspaceActivity
	WorkspaceAssignments
)

type FolderNode struct {
	ID   string
	Name string
	// DriveID, if not empty, indicates this node lives in a different
	// Drive than the Team's (shortcut/remoteItem case, e.g. Class Materials).
	DriveID string
}

type Model struct {
	client       *graph.Client
	teams        []graph.Team
	teamsLoaded  bool
	channels     []graph.Channel
	messages     []graph.Message
	files        []graph.DriveItem
	viewMode     ViewMode
	workspace    Workspace
	chats        []graph.Chat
	selectedChat int
	chatsLoaded  bool
	chatErr      error
	selfID       string
	selectedTeam int
	loadedConvID string
	prefs        Preferences
	selectedChan int
	selectedFile int
	focusLeft    bool // true = focus on left panel (teams/channels)
	focusList    int  // 0 = teams, 1 = channels (within left panel)
	loading      bool
	err          error
	capabilities map[string]CapabilityState
	width        int
	height       int

	// Viewports and state
	leftVp           viewport.Model
	viewport         viewport.Model
	ready            bool
	channelErr       error
	folderStack      []FolderNode // Stack of nodes for navigating back in subfolders and building the path
	currentFilesRoot FolderNode   // Root node of the current channel (holds DriveID for private channels)

	// File downloads
	currentFilesDriveID string       // "" = default team drive; otherwise explicit drive ID
	selectedFiles       map[int]bool // indices marked for multi-download
	// dmFilesConvID is the DM conversation m.files was aggregated from, so a
	// message poll only carries the selection over within the same chat.
	dmFilesConvID      string
	confirmingDownload bool // true while the confirmation popup is showing
	downloadTargets    []graph.DriveItem
	downloadStatus     string                       // result message
	downloadStatusID   int                          // increments with each download, prevents an old clear from erasing a new status
	downloading        bool                         // true while downloading
	folderCache        map[string][]graph.DriveItem // folder cache: folderID → contents
	filesRefreshing    bool                         // true while a background files auto-refresh is in flight

	// channelID → teamID map for navigation from notifications
	channelToTeam map[string]string

	// teamThreadID is the threadId of the current team's General channel
	teamThreadID string

	// Thread view
	messageCursor   int
	cursorMode      bool
	showThread      bool
	threadParentID  string
	threadParentMsg graph.Message
	threadViewport  viewport.Model
	threadCursor    int // 0 = parent, 1..N = replies
	isReplyTyping   bool

	// pendingThreadOpenID is the root message ID a notification's "go to
	// channel" navigation wants to land on exactly; consumed (found or not)
	// by the next messagesMsg so it never leaks into unrelated loads.
	pendingThreadOpenID string

	// pendingChannelOpenID is the channel ID a cached-team notification jump
	// is waiting for: the team was known but its channel list wasn't loaded
	// in memory yet, so loadChannelsCmd was dispatched first. Consumed by the
	// next channelsMsg, which selects the channel and loads its messages.
	pendingChannelOpenID string

	// navRequestID tags the in-flight cache-miss notification lookup
	// (navigateToThreadCmd). It's bumped whenever that lookup is superseded
	// by another navigation, so a late-arriving result can recognize it's
	// stale and avoid teleporting the user back to where it pointed.
	navRequestID int

	// Reactions
	showReactionPicker bool
	reactionCursor     int
	reactionTargetID   string
	reactionOptions    []string // keys
	reactionPending    bool

	// Edit message
	showEditPopup    bool
	editInput        textarea.Model
	editRows         int // wrapped rows the edited text takes
	editMessageID    string
	editOriginalBody string
	editBody         graph.EditableMessage // the message as it was, with the parts kept as is
	editNewImage     *PendingImage         // clipboard image to add; nil Data while it loads
	editErr          string
	editSaving       bool
	editBlocked      bool // the message cannot be edited as text; only show why
	shiftEnter       bool // the terminal confirmed it reports Shift+Enter

	// Delete message
	showDeleteMsgPopup bool
	deleteMsgID        string

	// Mention autocomplete
	mentionQuery       string             // text after the active @, e.g. "mon"
	mentionSuggestions []graph.TeamMember // filtered list
	mentionCursor      int                // selected index in the popup
	showMentionPopup   bool
	mentionAtPos       int // position of the @ in the textarea value

	// Pagination
	messagesBackwardLink string // URL for loading older messages
	loadingMore          bool   // true while fetching older messages
	forceScrollBottom    bool   // true when we should force scroll to bottom on next message load

	// Input for sending messages
	input textarea.Model
	// inputRows is the number of wrapped rows the composer text takes.
	inputRows int
	isTyping  bool

	// Pending clipboard images (not uploaded yet)
	pendingImages []PendingImage

	// failedDraft is restored after a failed send; replay remains an explicit
	// user action rather than an automatic retry.
	failedDraft *messageDraft

	// Reply-to message in DM cursor mode; nil when not replying
	replyToMsg *graph.Message

	// Search in chat
	isSearching      bool
	searchInput      textinput.Model
	searchQuery      string
	searchCursor     int // index of the currently highlighted result (within the filtered list)
	searchMatchCount int // number of messages that match the current query

	// Token renewal
	tokenRenewing             bool
	tokenRenewingType         string // "graph", "fabric", "web", "notif", "edu"
	tokenRenewErr             string
	tokenRenewalQueue         []string
	tokenRenewFailures        []string
	renewalAttemptGeneration  map[string]uint64
	renewalAttempted          map[string]bool
	renewalRetryable          map[string]bool
	renewalFailureGeneration  map[string]uint64
	tokenRenewalFrame         int
	tokenRenewalSpinnerActive bool
	debug                     bool
	renewal                   *renewalOwner
	eduRenewalPending         bool // helper succeeded; Assignments must still accept the token
	renewalBatch              bool
	batchJobs                 []string             // queue entries owned by the running batch
	batchProcess              *helpers.AuthProcess // owned by renewal; stopped on stream errors
	batchID                   string
	batchStarted              bool
	batchTerminal             bool
	batchTerminalState        string
	batchGeneration           uint64
	batchReadyProvider        string
	batchPublishedProviders   map[string]bool
	batchRequestedProviders   map[string]bool
	batchEventScanner         *bufio.Scanner
	batchEventWait            chan error
	batchDraining             bool
	batchStreamErr            error

	// User
	userName string

	// Self-healing retries: if startup loads failed silently (transient
	// network error, race with token renewal), the poll tick retries them
	// until they converge. Each attempt is rate-limited and bounded.
	selfIDRetryUntil time.Time
	selfIDRetryCount int
	teamsRetryUntil  time.Time
	teamsRetryCount  int

	// Help Menu
	showHelp bool

	// Presence (selection)
	showPresenceMenu bool
	presenceCursor   int
	presenceOptions  []string
	presenceError    string

	// Auth menu (Ctrl+L: interactive sign-in, headless renewal, engine switch)
	showAuthMenu        bool
	authMenuCursor      int
	authMenuOptions     []string
	authStatusNotice    string
	interactionEngine   string
	silentRenewalStatus string

	// Last preferred presence set via the menu, so a slow Graph refresh cannot
	// override the optimistic value within the propagation window.
	preferredPresence      string
	preferredPresenceSetAt time.Time

	// Activity / Notifications
	notifications           []graph.NotificationItem
	notifLoaded             bool
	notificationsRefreshing bool
	selectedNotif           int
	notifErr                error
	activityFilter          NotifFilter
	mobileMode              bool

	// Latest release tag when an update is available (from the GitHub check).
	latestVersion string
	// updateBannerUntil bounds how long the update notice is shown as the
	// exclusive footer content. Zero means no banner is displayed.
	updateBannerUntil time.Time
	// updateNotice is a quiet footer message used when the release check
	// cannot run, for example because GitHub rate-limited anonymous requests.
	updateNotice      string
	updateNoticeUntil time.Time
	// Update UI state: confirmation, installation, success or failure.
	updateStage     string
	updateErr       error
	updateRestarted bool
	pendingRestart  bool
	shouldRestart   bool

	// Assignments / Tasks
	assignments      []graph.Assignment
	assignLoaded     bool
	selectedAssign   int
	assignFileCursor int
	assignErr        error
	assignFilter     ActivityFilter
	assignGeneration uint64 // discard responses issued before the latest EDU renewal

	// DM polling
	chatUnread            map[string]bool   // chatID → has unread messages
	presence              map[string]string // userID → Availability (Available, Busy, Away, Offline, etc.)
	dmSectionCollapsed    bool
	groupSectionCollapsed bool
	cursorOnDMHeader      bool
	cursorOnGroupHeader   bool

	// File preview
	previewing      bool   // true while showing file preview
	previewContent  string // file content to display
	previewFileName string // name of the file being previewed

	// New DM creation
	showNewDMPopup bool
	newDMQuery     textinput.Model
	newDMResults   []graph.UserSearchResult
	newDMCursor    int
	newDMErr       string

	// File upload
	uploading bool

	// Directory picker
	showDirPicker bool
	dirPicker     directorypicker.Model
	pickerPurpose string // "download" or "upload"

	// Create team
	showCreateTeamPopup bool
	createTeamInput     textinput.Model
	createTeamErr       string
	teamCreating        bool

	// Create channel
	showCreateChannelPopup bool
	createChannelInput     textinput.Model
	createChannelType      string // "Standard", "Private", "Shared"
	createChannelStep      int    // 0=name, 1=type
	createChannelErr       string

	// Show hidden teams
	showHidden bool
	// Show hidden channels
	showHiddenChannels bool

	// File management
	showFileInfo          bool
	showDeleteFilePopup   bool
	showCreateFolderPopup bool
	createFolderInput     textinput.Model
	createFolderErr       string

	// Delete confirmations
	showDeleteChannelPopup bool
	showDeleteTeamPopup    bool

	// Info panels
	showTeamInfo bool
	teamInfo     *graph.Team
	channelInfo  *graph.Channel

	// Team members
	showMembersPopup      bool
	teamMembers           []graph.TeamMember
	membersLoading        bool
	membersLoadSilent     bool // true when loading members for mention resolution, not for display
	membersCursor         int
	showRemoveMemberPopup bool

	// Add member (team)
	showAddMemberPopup bool
	addMemberInput     textinput.Model
	addMemberErr       string

	// Add member to channel
	showAddChannelMemberPopup    bool
	addChannelMemberInput        textinput.Model
	addChannelMemberResults      []graph.TeamMember
	addChannelMemberCursor       int
	addChannelMemberErr          string
	showRemoveChannelMemberPopup bool
	channelMemberCursor          int
	showChangeChannelRolePopup   bool
	changeChannelRoleCursor      int // 0 = Owner, 1 = Member
	channelRoleErr               string

	// Channel members (separate from team members)
	channelMembers []graph.TeamMember
}

func New(client *graph.Client, userName string, debug bool) Model {
	ta := textarea.New()
	ta.Placeholder = composerPlaceholder("Ctrl+J")
	ta.ShowLineNumbers = false
	ta.CharLimit = 4000
	ta.SetWidth(50)
	ta.SetHeight(1)
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	ta.BlurredStyle.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))

	newDMInput := textinput.New()
	newDMInput.Placeholder = "Search by name..."
	newDMInput.CharLimit = 64
	newDMInput.Width = 40

	createTeamInput := textinput.New()
	createTeamInput.Placeholder = "Team name..."
	createTeamInput.CharLimit = 64
	createTeamInput.Width = 40

	createChannelInput := textinput.New()
	createChannelInput.Placeholder = "Channel name..."
	createChannelInput.CharLimit = 64
	createChannelInput.Width = 40

	addMemberInput := textinput.New()
	addMemberInput.Placeholder = "Search by name..."
	addMemberInput.CharLimit = 64
	addMemberInput.Width = 40

	addChannelMemberInput := textinput.New()
	addChannelMemberInput.Placeholder = "Filter team members..."
	addChannelMemberInput.CharLimit = 64
	addChannelMemberInput.Width = 40

	createFolderInput := textinput.New()
	createFolderInput.Placeholder = "Folder name..."
	createFolderInput.CharLimit = 255
	createFolderInput.Width = 40

	searchInput := textinput.New()
	searchInput.Placeholder = "Search in chat..."
	searchInput.CharLimit = 64
	searchInput.Width = 40

	editInput := textarea.New()
	editInput.ShowLineNumbers = false
	editInput.FocusedStyle.CursorLine = lipgloss.NewStyle()
	editInput.CharLimit = 4000
	editInput.SetWidth(60)
	editInput.SetHeight(1)

	prefs := loadPrefs()

	capabilities := map[string]CapabilityState{
		CapabilityGraph: CapabilityMissing,
		CapabilityWeb:   CapabilityMissing,
		CapabilityNotif: CapabilityMissing,
		CapabilityEDU:   CapabilityMissing,
	}
	credentials := client.Credentials()
	if credentials.Graph.Token != "" {
		capabilities[CapabilityGraph] = CapabilityReady
	}
	if credentials.Web.Token != "" {
		capabilities[CapabilityWeb] = CapabilityReady
	}
	if credentials.Notif.Token != "" {
		capabilities[CapabilityNotif] = CapabilityReady
	}
	if credentials.EDU.Token == "" {
		capabilities[CapabilityEDU] = CapabilityMissing
	} else if credentials.EDUCookie.Token == "" && credentials.Cookie.Token == "" {
		capabilities[CapabilityEDU] = CapabilityMissing
	} else {
		capabilities[CapabilityEDU] = CapabilityReady
	}

	m := Model{
		client:                   client,
		focusLeft:                true,
		focusList:                0,
		loading:                  false,
		capabilities:             capabilities,
		input:                    ta,
		searchInput:              searchInput,
		editInput:                editInput,
		createFolderInput:        createFolderInput,
		newDMQuery:               newDMInput,
		createTeamInput:          createTeamInput,
		createChannelInput:       createChannelInput,
		createChannelType:        "Standard",
		addMemberInput:           addMemberInput,
		addChannelMemberInput:    addChannelMemberInput,
		assignFilter:             FilterUpcoming,
		prefs:                    prefs,
		notificationsRefreshing:  credentials.Notif.Token != "",
		notifLoaded:              credentials.Notif.Token == "",
		assignLoaded:             credentials.EDU.Token == "" || (credentials.EDUCookie.Token == "" && credentials.Cookie.Token == ""),
		chatUnread:               make(map[string]bool),
		presence:                 make(map[string]string),
		selectedFiles:            make(map[int]bool),
		folderCache:              make(map[string][]graph.DriveItem),
		channelToTeam:            make(map[string]string),
		userName:                 userName,
		debug:                    debug,
		renewal:                  &renewalOwner{},
		renewalAttemptGeneration: make(map[string]uint64),
		renewalAttempted:         make(map[string]bool),
		renewalRetryable:         make(map[string]bool),
		renewalFailureGeneration: make(map[string]uint64),
		presenceOptions:          []string{"Available", "Busy", "DoNotDisturb", "BeRightBack", "Away", "Reset (Automatic)"},
		authMenuOptions: []string{
			"Sign in / Re-authenticate (visible browser)",
			"Renew tokens silently (headless)",
			"Use chromedp engine (default)",
			"Use Playwright engine (opt-in)",
		},
		reactionOptions: []string{"like", "heart", "laugh", "surprised", "sad", "angry"},
	}
	loadPrefsIntoModel(&m, prefs)
	m.refreshSilentRenewalStatus()
	return m
}

// WithUpdateResult shows the completed Windows handoff on the next launch.
func (m Model) WithUpdateResult(err error) Model {
	m.updateErr = err
	if err != nil {
		m.updateStage = "error"
	} else {
		m.updateStage = "done"
		m.updateRestarted = true
	}
	return m
}

// ShouldRestart reports whether the application should re-execute itself
// after cleanly shutting down the TUI to run an updated binary.
func (m Model) ShouldRestart() bool {
	return m.shouldRestart
}

// WithRestart sets whether the model requests a process restart upon exit.
func (m Model) WithRestart(restart bool) Model {
	m.shouldRestart = restart
	return m
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		refreshTickCmd(), initialPresenceTickCmd(), unreadSweepCmd(),
		filesRefreshTickCmd(), checkUpdateCmd(),
	}
	credentials := m.client.Credentials()
	if credentials.Graph.Token != "" {
		cmds = append(cmds, loadTeamsCmd(m.client), loadChatsCmd(m.client), loadMeCmd(m.client))
	}
	if credentials.Notif.Token != "" {
		cmds = append(cmds, loadNotificationsCmd(m.client))
	}
	if credentials.EDU.Token != "" && (credentials.EDUCookie.Token != "" || credentials.Cookie.Token != "") {
		cmds = append(cmds, loadAssignmentsCmd(m.client, false, m.assignGeneration))
	}
	if renewal := scheduleNextRenewal(&m, time.Now()); renewal != nil {
		cmds = append(cmds, renewal)
	}
	return tea.Batch(cmds...)
}

func (m *Model) restoreFailedDraft() {
	if m.failedDraft == nil {
		return
	}
	draft := m.failedDraft
	m.input.SetValue(draft.text)
	m.pendingImages = append([]PendingImage(nil), draft.images...)
	m.replyToMsg = draft.replyTo
	m.threadParentID = draft.replyParentID
	m.isTyping = !draft.threadReply
	m.isReplyTyping = draft.threadReply
	m.showThread = draft.threadReply || m.showThread
	m.input.Focus()
	m.failedDraft = nil
	m.recalculateViewportHeight()
}

func (m Model) activeConversationID() string {
	if m.workspace == WorkspaceDMs {
		if m.selectedChat < len(m.chats) {
			return m.chats[m.selectedChat].ID
		}
		return ""
	}
	if m.selectedChan < len(m.channels) {
		return m.channels[m.selectedChan].ID
	}
	return ""
}
