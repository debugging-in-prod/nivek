package api

const (
	HelloWorld = "/"

	GetTwitchStart    = "/auth/twitch/start"
	GetTwitchCallback = "/auth/twitch/callback"

	TwitchWebhookSubscriptionRequest = "/eventsub"

	GetGlobalEnabledCommands = "/commands"

	PostLogout         = "/logout"
	GetUserProfile     = "/profile"
	GetUserTasks       = "/user/:id/task"
	PostCreateUserTask = "/user/:id/task"
	GetFishingScore    = "/fishing"

	PostWeather = "/weather"

	// Personalised line beside the dashboard header greeting, session channel
	// only. {} unless GREETING_LLM_ENABLED is on (docs/LOCAL_GREETING_LLM.md).
	GetGreeting = "/greeting"

	GetAutoShoutChatters       = "/auto-shout"
	PostCreateAutoShoutChatter = "/auto-shout"
	PutUpdateAutoShoutChatter  = "/auto-shout/:id"
	DeleteAutoShoutChatter     = "/auto-shout/:id"

	GetDadResponses       = "/dad"
	PostCreateDadResponse = "/dad"
	DeleteDadResponse     = "/dad/:id"

	// Authed (dashboard) recurring-message CRUD. GET/POST share "/promo" and
	// PUT/DELETE share "/promo/:id" — distinct HTTP methods, so Echo does not
	// treat them as duplicate routes.
	GetPromos       = "/promo"
	PostCreatePromo = "/promo"
	PutUpdatePromo  = "/promo/:id"
	DeletePromo     = "/promo/:id"

	// Dashboard toggle: the logged-in broadcaster opts the bot in/out of their
	// own chat. Current state is read from GetUserProfile (bot_opt_in).
	PutBotOptIn = "/bot-optin"

	// Dashboard editors for the logged-in channel's own custom commands and
	// its per-channel overrides of the global built-ins (:id = command id).
	GetChannelCustomCommands       = "/channel/commands"
	PostCreateChannelCustomCommand = "/channel/commands"
	PutUpdateChannelCustomCommand  = "/channel/commands/:id"
	DeleteChannelCustomCommand     = "/channel/commands/:id"
	GetChannelCommandSettings      = "/channel/command-settings"
	PutChannelCommandSetting       = "/channel/command-settings/:id"
	DeleteChannelCommandSetting    = "/channel/command-settings/:id"

	// Dashboard On/Off switches for the bot's activities (:key = activity.Key),
	// session channel only.
	GetChannelActivities = "/channel/activities"
	PutChannelActivity   = "/channel/activities/:key"

	GetStalk    = "/stalk"
	PostStalk   = "/stalk"
	DeleteStalk = "/stalk"

	// Dashboard Bits goal (B6): the session user's own channel only. DELETE
	// cancels the active goal. Same logic as the bot's /bot/goal routes
	// (overlayrelay.GoalManager).
	GetGoal    = "/goal"
	PostGoal   = "/goal"
	DeleteGoal = "/goal"

	// Dashboard Currency & Slots settings: the session user's own
	// nivek.channel_currency_settings row. PUT replaces the whole row.
	GetCurrencySettings = "/currency/settings"
	PutCurrencySettings = "/currency/settings"

	// Public usage analytics (issue #177): aggregate counts + public Twitch
	// names only, cached 60s in core-api.
	GetPublicStats = "/stats/public"

	GetDFSnapshot  = "/df/snapshot"
	PostDFSnapshot = "/df/snapshot"

	// Overlay relay. The webhook is public (Twitch signs it); the device routes
	// are dashboard-session authenticated; connect authenticates with a device
	// token in the websocket handshake.
	PostOverlayEventSub  = "/overlay/eventsub"
	PostOverlayExtension = "/overlay/extension"
	// Read-only Bits goal for the Twitch Extension panel, authenticated by the
	// viewer's Extension identity token (the channel comes from that token).
	GetOverlayExtensionGoal = "/overlay/extension/goal"
	GetOverlayConnect       = "/overlay/connect"
	GetOverlayDevices       = "/overlay/device"
	PostCreateOverlayDevice = "/overlay/device"
	DeleteOverlayDevice     = "/overlay/device/:id"
	// Gated download of the overlay build: dashboard-session authenticated, then
	// restricted to a whitelist of Twitch logins (redistribution POC).
	GetOverlayDownload = "/overlay/download"
	// Sanitized diagnostics log upload from the overlay app, authenticated by
	// the overlay device token as a bearer header (docs/OVERLAY_DIAGNOSTICS.md).
	PostOverlayDiagnostics = "/overlay/diagnostics"
	// Outbound Twitch calls the overlay makes as its broadcaster,
	// authenticated by the overlay device token as a bearer header
	// (docs/OVERLAY_API.md).
	GetOverlayTwitchUser          = "/overlay/twitch/user"
	GetOverlayTwitchUserColor     = "/overlay/twitch/user/color"
	GetOverlayTwitchStreams       = "/overlay/twitch/streams"
	PostOverlayTwitchChat         = "/overlay/twitch/chat"
	PostOverlayTwitchAnnouncement = "/overlay/twitch/announcement"
	PostOverlayTwitchShoutout     = "/overlay/twitch/shoutout"
	PostOverlayTwitchRaid         = "/overlay/twitch/raid"
	PutOverlayTwitchChannel       = "/overlay/twitch/channel"
	GetOverlayTwitchRewards       = "/overlay/twitch/rewards"
	PutOverlayTwitchReward        = "/overlay/twitch/rewards/:id"

	PutCreateNewUser              = "/bot/channels/create"
	GetActiveChannels             = "/bot/channels/active"
	PostHealLegacyUser            = "/bot/channels/heal"
	PostBotBreadIncrement         = "/bot/bread/increment"
	GetBotBreadTotal              = "/bot/bread/total"
	PostBotLurkMessage            = "/bot/lurk/message"
	PostBotFishGo                 = "/bot/fish/go"
	PutBroadcasterState           = "/bot/channels/putstate"
	PostBotOptOut                 = "/bot/channels/optout"
	PostBotOptInCheck             = "/bot/channels/optin"
	PostBotDadRandom              = "/bot/dad"
	PostBotDadAdd                 = "/bot/dad/add"
	PostBotDadRemove              = "/bot/dad/remove"
	PostBotDadUsage               = "/bot/dad/usage"
	PostBotDadIncrement           = "/bot/dad/increment"
	PostBotUpdateHangmanGameState = "/bot/hangman/upsert"
	GetBotChannelCommands         = "/bot/commands/:bid"
	PostBotCommandUse             = "/bot/commands/use"
	PostBotManageChannelCommand   = "/bot/commands/manage"
	GetBotActivities              = "/bot/activities/:bid"
	GetBotAutoShouters            = "/bot/autoshout/:bid"
	PostBotAutoShoutIncrement     = "/bot/autoshout/increment"
	PostBotPromoCreate            = "/bot/promo"
	GetBotPromos                  = "/bot/promos"
	PostBotPromoEditLast          = "/bot/promo/edit-last"
	PostBotPromoDeleteLast        = "/bot/promo/delete-last"
	GetBotStalkTarget             = "/bot/stalk"
	PostBotStalkSet               = "/bot/stalk"
	PostBotStalkClear             = "/bot/stalk/clear"
	PostBotStalkLastMessage       = "/bot/stalk/last"
	GetBotQuote                   = "/bot/quote"
	PostBotQuoteAdd               = "/bot/quote/add"
	PostBotQuoteDelete            = "/bot/quote/delete"
	PostBotCommandUsage           = "/bot/stats/usage"
	// Per-channel bonus currency. All are POST: balance performs the lazy
	// starting grant, so it writes.
	PostBotSlotsSpin       = "/bot/slots/spin"
	PostBotCurrencyBalance = "/bot/balance"
	PostBotSlotsRefill     = "/bot/slots/refill"
	// PostBotRouletteSpin is one !roulette spin on the same currency.
	PostBotRouletteSpin = "/bot/roulette/spin"
	// GetBotCurrencyTop is the !top leaderboard: read-only, so GET.
	GetBotCurrencyTop = "/bot/balance/top"
	// Group Bits goal (!goal, mods only): status is read-only, create and
	// cancel write. Add is the broadcaster-only manual test add
	// (!goal add <bits>).
	GetBotGoal        = "/bot/goal"
	PostBotGoalCreate = "/bot/goal"
	PostBotGoalCancel = "/bot/goal/cancel"
	PostBotGoalAdd    = "/bot/goal/add"
	// PostBotOverlayCommand pushes one chat command to the connected overlay.
	// Live only: nothing is stored or replayed.
	PostBotOverlayCommand = "/bot/overlay/command"
	// PostBotOverlayActivity pushes a channel's chat activity level to the
	// connected overlay. Live only, like PostBotOverlayCommand.
	PostBotOverlayActivity = "/bot/overlay/activity"

	PostBotJoinChannel = "/internal/join"
	PostBotPartChannel = "/internal/part"
	// PostBotRecentChat reads a live channel's last few chat messages from the
	// bot's memory. Registered only when GREETING_LLM_ENABLED is on.
	PostBotRecentChat = "/internal/recent-chat"
)

// RecentChatResponse is the bot's answer to PostBotRecentChat, oldest first.
type RecentChatResponse struct {
	Messages []string `json:"messages"`
}
