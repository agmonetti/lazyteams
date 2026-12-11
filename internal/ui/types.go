package ui

import (
	"time"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
)

type tickMsg struct{}
type presenceTickMsg struct{}
type messageSentMsg struct{}
type messageSendErrMsg struct{ err error }
type filesMsg struct {
	files    []graph.DriveItem
	folderID string
	// preserve keeps the current file selection and scroll position when this
	// is a background auto-refresh instead of a fresh navigation.
	preserve bool
}
type filesErrMsg struct{ err error }
type chatsMsg struct{ chats []graph.Chat }
type chatsErrMsg struct{ err error }
type meMsg struct{ id string }
type meErrMsg struct{ err error }
type selfChatDiscoveredMsg struct {
	id              string
	newlyDiscovered bool
}

type navigateToThreadMsg struct {
	threadID  string
	teamID    string
	channels  []graph.Channel
	rootMsgID string
	// requestID ties this result back to the navRequestID that was current
	// when the lookup was dispatched; a mismatch means it's been superseded.
	requestID int
}
type navigateToChatMsg struct {
	chatID    string
	chats     []graph.Chat
	rootMsgID string
	requestID int
}
type markNotifReadMsg struct{ err error }

// updateCheckMsg carries the result of the GitHub release check. latest is
// empty when no update is available or the check failed silently. notice is
// set when the anonymous check was rate-limited and the gh fallback failed.
type updateCheckMsg struct {
	latest string
	notice string
}

// updateBannerExpiredMsg hides the update notice after its display window.
type updateBannerExpiredMsg struct{}

// updateNoticeExpiredMsg hides the quiet rate-limit notice.
type updateNoticeExpiredMsg struct{}

type updateInstallMsg struct{ err error }

type updateRestartMsg struct{}

type authEventMsg struct {
	event auth.AuthEvent
	err   error
}

type tokenRenewedMsg struct {
	tokenType string
	err       error
}

type renewalTimerMsg struct {
	provider   string
	generation uint64
	expiresAt  time.Time
}

type tokenRenewalTickMsg struct{}

type tokenCheckDoneMsg struct {
	expired []string
}

type searchUsersMsg struct{ results []graph.UserSearchResult }
type searchUsersErrMsg struct{ err error }
type createDMMsg struct{ chat graph.Chat }
type createDMErrMsg struct{ err error }
type channelRootMsg struct {
	channelID string
	node      FolderNode
	err       error
}

type uploadDoneMsg struct {
	item graph.DriveItem
	err  error
}

type createTeamMsg struct{ err error }
type reloadTeamsAfterCreateMsg struct{}

type createChannelMsg struct{ err error }

type deleteChannelMsg struct{ err error }
type deleteTeamMsg struct{ err error }
type createFolderDoneMsg struct{ item graph.DriveItem }
type deleteFileDoneMsg struct{}

type teamInfoMsg struct{ team *graph.Team }
type teamInfoErrMsg struct{ err error }
type channelInfoMsg struct{ channel *graph.Channel }
type channelInfoErrMsg struct{ err error }

type channelMembersMsg struct{ members []graph.TeamMember }
type channelMembersErrMsg struct{ err error }

type teamMembersMsg struct{ members []graph.TeamMember }
type teamMembersErrMsg struct{ err error }
type addMemberMsg struct{ err error }
type removeMemberMsg struct{ err error }
type addChannelMemberMsg struct {
	err    error
	member graph.TeamMember
}
type removeChannelMemberMsg struct {
	err    error
	userID string
}
type updateChannelMemberRoleMsg struct {
	err    error
	userID string
	role   string
}

type delayedReloadChannelsMsg struct{}
type delayedReloadTeamsMsg struct{}

type pollChatsMsg struct {
	chats []graph.Chat
	err   error
}

type presenceTickResultMsg struct {
	presences map[string]string
}

type setPresenceMsg struct {
	err error
}

type downloadDoneMsg struct {
	results []string
}

type clearDownloadStatusMsg struct{ id int }

type threadReplySentMsg struct{}
type threadReplySendErrMsg struct{ err error }

type addReactionMsg struct{ err error }
type removeReactionMsg struct{ err error }

type editMessageMsg struct{ err error }
type deleteMessageMsg struct{ err error }

type loadMoreMessagesMsg struct {
	messages     []graph.Message
	backwardLink string
	err          error
}

type reactionsLoadedMsg struct {
	messageID string
	reactions map[string]bool
	err       error
}

type previewResultMsg struct {
	content     string
	fileName    string
	err         error
	openBrowser bool
	status      string
}

// unreadSweepMsg fires a periodic re-check of every chat's consumption
// horizon so DMs arriving in existing conversations surface the unread badge.
type unreadSweepMsg struct{}

// unreadSweepWaveMsg carries the next batch of chats to check for unread
// DM activity. It is produced by unreadSweepWaveCmd to back off the fan-out.
type unreadSweepWaveMsg struct {
	chats []graph.Chat
}

// filesRefreshMsg fires a periodic auto-refresh of the currently shown
// drive folder so files uploaded by others appear without restarting.
type filesRefreshMsg struct{}

// filesRefreshErrMsg is a background files auto-refresh failure. It is
// handled silently (the previous list stays visible) to avoid interrupting
// the user during a transient network hiccup.
type filesRefreshErrMsg struct {
	err error
}
