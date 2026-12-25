package routes

import (
	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints"
	activityEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/activity"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/autoshout"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/bot"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/channelcmd"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/commands"
	currencyEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/currency"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/dad"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/df"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/fishing"
	goalEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/goal"
	greetingEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/greeting"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/overlay"
	promoEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/promo"
	stalkEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/stalk"
	statsEp "github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/stats"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/task"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/user"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/user/auth"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/weather"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaytwitch"
)

// RegisterRoutes mounts every core-api route. overlaySubLocks and
// overlayEnabledSubs are process-local overlay EventSub state that main.go
// also hands to the boot-time ReconcileOverlaySubscriptions, so both must be
// the same instances here: overlaySubLocks is the per-broadcaster lock for
// every change to a broadcaster's overlay subscriptions (see
// overlay.NewSubscriptionLocks), and overlayEnabledSubs records which overlay
// subscription types Twitch confirmed per broadcaster, reported in the
// overlay's ready frame and pushed to a connected overlay as a
// "subscriptions" frame whenever it changes.
func RegisterRoutes(svc nivek.NivekService, e *echo.Group, overlaySubLocks *overlayrelay.KeyedMutex, overlayEnabledSubs *overlayrelay.EnabledSubscriptions) {
	// Overlay relay. The registry is process-local shared state: the EventSub
	// webhook writes to it and the websocket endpoint reads from it, so every
	// overlay route must be handed the same instance.
	overlayRelay := overlayrelay.NewService(svc)
	overlayRegistry := overlayrelay.NewRegistry()
	// Every change to a broadcaster's confirmed overlay subscription types
	// (boot reconcile, device mint/revoke, settings save, webhook
	// verification, revocation) reaches their connected overlay as a
	// "subscriptions" frame. PushSubscriptions never blocks, as OnChange
	// requires.
	overlayEnabledSubs.OnChange(overlayRegistry.PushSubscriptions)
	// One per-broadcaster append+push lock for every overlay event producer
	// (EventSub webhook, Bits extension, !slots spins). Separate locks per
	// producer would let two of them push seq N+1 before seq N for the same
	// broadcaster, and the overlay's cursor would then skip seq N.
	overlayIngestLocks := overlayrelay.NewKeyedMutex()

	// Keeps a channel's redemption EventSub subscription in line with its
	// currency settings (channel points buy coins without an overlay device),
	// in the background. It runs after every currency settings save and every
	// sign-in, so a broadcaster who signs in again to grant
	// channel:read:redemptions is subscribed without waiting for a save or a
	// restart.
	channelPointsSync := overlay.NewChannelPointsSubscriptionSync(svc, overlayRelay, overlaySubLocks, overlayEnabledSubs)

	// Twitch calls the overlay makes as its broadcaster. Sign-in stores the
	// token these use, so the callback and the overlay routes share the one
	// instance (which also serialises token refreshes).
	coreCfg, _ := svc.CustomConfig().(coreconfig.CoreAPIConfig)
	overlayTwitch := overlaytwitch.NewService(svc, overlaytwitch.Config{
		ClientID:     coreCfg.TwitchClientID,
		ClientSecret: coreCfg.TwitchClientSecret,
	})

	e.GET(apilib.HelloWorld, endpoints.NewIndexEndpoint(svc))

	// OAuth endpoints are public. They create the local HttpOnly session cookie
	// only after state validation and a successful Twitch identity lookup.
	e.GET(apilib.GetTwitchStart, auth.NewTwitchStartEndpoint(svc))
	e.GET(apilib.GetTwitchCallback, auth.NewTwitchCallbackEndpoint(svc, overlayTwitch, channelPointsSync))

	// Logout must remain callable with an expired or corrupt JWT so the browser
	// can always clear stale cookies.
	e.POST(apilib.PostLogout, auth.NewLogoutEndpoint(svc))

	// Shared by website + bot. Global Commands are publicly accessible, I can't think
	// of a good reason to gate the bot's fetch behind a privkey while letting an identical
	// one run without any auth. Either both need auth or neither, and I think neither is
	// the proper handling for this
	e.GET(apilib.GetGlobalEnabledCommands, commands.NewGetCommandsEndpoint(svc))

	// Public usage analytics (issue #177). No auth: aggregate counts and public
	// Twitch names only; cached in memory for 60s.
	e.GET(apilib.GetPublicStats, statsEp.NewGetPublicStatsEndpoint(svc))

	authenticated := nivekmiddleware.NewJWTMiddleware(svc).Middleware()
	e.GET(apilib.GetUserProfile, user.NewGetProfileEndpoint(svc), authenticated)
	e.PUT(apilib.PutBotOptIn, user.NewPutBotOptInEndpoint(svc), authenticated)
	e.GET(apilib.GetUserTasks, task.NewGetUserTasksEndpoint(svc), authenticated)
	e.POST(apilib.PostCreateUserTask, task.NewPostCreateUserTaskEndpoint(svc), authenticated)
	e.POST(apilib.PostWeather, weather.NewGetWeatherEndpoint(svc), authenticated)
	e.GET(apilib.GetGreeting, greetingEp.NewGetGreetingEndpoint(svc), authenticated)
	e.GET(apilib.GetFishingScore, fishing.NewGetFishingScoreEndpoint(svc), authenticated)

	e.GET(apilib.GetAutoShoutChatters, autoshout.NewGetAutoShoutChattersEndpoint(svc), authenticated)
	e.POST(apilib.PostCreateAutoShoutChatter, autoshout.NewCreateAutoShoutChatterEndpoint(svc), authenticated)
	e.PUT(apilib.PutUpdateAutoShoutChatter, autoshout.NewUpdateAutoShoutChatterEndpoint(svc), authenticated)
	e.DELETE(apilib.DeleteAutoShoutChatter, autoshout.NewDeleteAutoShoutChatterEndpoint(svc), authenticated)

	e.GET(apilib.GetDadResponses, dad.NewGetDadResponsesEndpoint(svc), authenticated)
	e.POST(apilib.PostCreateDadResponse, dad.NewCreateDadResponseEndpoint(svc), authenticated)
	e.DELETE(apilib.DeleteDadResponse, dad.NewDeleteDadResponseEndpoint(svc), authenticated)

	e.GET(apilib.GetPromos, promoEp.NewGetPromosEndpoint(svc), authenticated)
	e.POST(apilib.PostCreatePromo, promoEp.NewCreatePromoEndpoint(svc), authenticated)
	e.PUT(apilib.PutUpdatePromo, promoEp.NewUpdatePromoEndpoint(svc), authenticated)
	e.DELETE(apilib.DeletePromo, promoEp.NewDeletePromoEndpoint(svc), authenticated)

	e.GET(apilib.GetOverlayDevices, overlay.NewListDevicesEndpoint(svc, overlayRelay, overlayRegistry), authenticated)
	e.POST(apilib.PostCreateOverlayDevice, overlay.NewCreateDeviceEndpoint(svc, overlayRelay, overlayRegistry, overlaySubLocks, overlayEnabledSubs), authenticated)
	e.DELETE(apilib.DeleteOverlayDevice, overlay.NewRevokeDeviceEndpoint(svc, overlayRelay, overlayRegistry, overlaySubLocks, overlayEnabledSubs), authenticated)
	e.GET(apilib.GetOverlayDownload, overlay.NewDownloadEndpoint(svc), authenticated)

	e.GET(apilib.GetChannelCustomCommands, channelcmd.NewListCustomEndpoint(svc), authenticated)
	e.POST(apilib.PostCreateChannelCustomCommand, channelcmd.NewCreateCustomEndpoint(svc), authenticated)
	e.PUT(apilib.PutUpdateChannelCustomCommand, channelcmd.NewUpdateCustomEndpoint(svc), authenticated)
	e.DELETE(apilib.DeleteChannelCustomCommand, channelcmd.NewDeleteCustomEndpoint(svc), authenticated)
	e.GET(apilib.GetChannelCommandSettings, channelcmd.NewListSettingsEndpoint(svc), authenticated)
	e.PUT(apilib.PutChannelCommandSetting, channelcmd.NewPutSettingEndpoint(svc), authenticated)
	e.DELETE(apilib.DeleteChannelCommandSetting, channelcmd.NewDeleteSettingEndpoint(svc), authenticated)

	e.GET(apilib.GetChannelActivities, activityEp.NewGetActivitiesEndpoint(svc), authenticated)
	e.PUT(apilib.PutChannelActivity, activityEp.NewUpdateActivityEndpoint(svc), authenticated)

	e.GET(apilib.GetStalk, stalkEp.NewGetStalkEndpoint(svc), authenticated)
	e.POST(apilib.PostStalk, stalkEp.NewSetStalkEndpoint(svc), authenticated)
	e.DELETE(apilib.DeleteStalk, stalkEp.NewClearStalkEndpoint(svc), authenticated)

	// Dashboard Bits goal: the session broadcaster's own channel only. Create
	// and cancel run the same overlayrelay.GoalManager as !goal and relay the
	// same "goal" frame, so they share the overlay relay, registry and ingest
	// lock. Never posts to chat.
	e.GET(apilib.GetGoal, goalEp.NewGetGoalEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), authenticated)
	e.POST(apilib.PostGoal, goalEp.NewCreateGoalEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), authenticated)
	e.DELETE(apilib.DeleteGoal, goalEp.NewCancelGoalEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), authenticated)

	// Dashboard Currency & Slots settings: the session broadcaster's own
	// channel_currency_settings row only. Never posts to chat.
	e.GET(apilib.GetCurrencySettings, currencyEp.NewGetSettingsEndpoint(svc), authenticated)
	// A save also syncs the channel's redemption EventSub subscription
	// (channelPointsSync above).
	e.PUT(apilib.PutCurrencySettings, currencyEp.NewPutSettingsEndpoint(svc, channelPointsSync), authenticated)

	// Public DF dashboard and HMAC-authenticated ingest.
	e.GET(apilib.GetDFSnapshot, df.NewGetSnapshotEndpoint(svc))
	e.POST(apilib.PostDFSnapshot, df.NewPostSnapshotEndpoint(svc))

	// Public: Twitch authenticates by signing the message, not by session, so
	// this route stays outside the JWT middleware and the credentialed CORS
	// policy.
	e.POST(apilib.PostOverlayEventSub, overlay.NewEventSubEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks, overlayEnabledSubs))
	// Public: the caller is a viewer's browser posting a Twitch-signed Bits
	// receipt, not a session. Its cross-origin browser POST needs the extension
	// origin allowed in the CORS policy (opened in main.go when configured).
	e.POST(apilib.PostOverlayExtension, overlay.NewExtensionEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks))
	// Public route, authenticated in the handler by the viewer's Extension
	// identity token (not a session): the panel's read-only Bits goal view.
	// The channel is the token's channel_id, never a request parameter.
	e.GET(apilib.GetOverlayExtensionGoal, overlay.NewGetExtensionGoalEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks))
	// Authenticated by device token inside the websocket handshake rather than
	// by session cookie: the client is a desktop app, and this keeps the
	// credential out of proxy access logs.
	e.GET(apilib.GetOverlayConnect, overlay.NewConnectEndpoint(svc, overlayRelay, overlayRegistry, overlayEnabledSubs))
	// Authenticated in the handler by the overlay device token (bearer
	// header), not by session: the caller is the desktop overlay app sending
	// a sanitized diagnostics log. Rate limited per device; bounded retention.
	e.POST(apilib.PostOverlayDiagnostics, overlay.NewPostDiagnosticsEndpoint(svc, overlayRelay))
	// Same device-token authentication, in the handler: the overlay acting on
	// Twitch as the device's owner, with the token stored at their sign-in.
	e.GET(apilib.GetOverlayTwitchUser, overlay.NewGetTwitchUserEndpoint(svc, overlayRelay, overlayTwitch))
	e.GET(apilib.GetOverlayTwitchUserColor, overlay.NewGetTwitchUserColorEndpoint(svc, overlayRelay, overlayTwitch))
	e.GET(apilib.GetOverlayTwitchStreams, overlay.NewGetTwitchStreamsEndpoint(svc, overlayRelay, overlayTwitch))
	e.POST(apilib.PostOverlayTwitchChat, overlay.NewPostTwitchChatEndpoint(svc, overlayRelay, overlayTwitch))
	e.POST(apilib.PostOverlayTwitchAnnouncement, overlay.NewPostTwitchAnnouncementEndpoint(svc, overlayRelay, overlayTwitch))
	e.POST(apilib.PostOverlayTwitchShoutout, overlay.NewPostTwitchShoutoutEndpoint(svc, overlayRelay, overlayTwitch))
	e.POST(apilib.PostOverlayTwitchRaid, overlay.NewPostTwitchRaidEndpoint(svc, overlayRelay, overlayTwitch))
	e.PUT(apilib.PutOverlayTwitchChannel, overlay.NewPutTwitchChannelEndpoint(svc, overlayRelay, overlayTwitch))
	e.GET(apilib.GetOverlayTwitchRewards, overlay.NewGetTwitchRewardsEndpoint(svc, overlayRelay, overlayTwitch))
	e.PUT(apilib.PutOverlayTwitchReward, overlay.NewPutTwitchRewardEndpoint(svc, overlayRelay, overlayTwitch))

	botAuth := nivekmiddleware.NewHMACMiddleware("BOT_API_HMAC_KEY")
	e.GET(apilib.GetActiveChannels, bot.NewGetActiveChannelsEndpoint(svc), botAuth)
	e.POST(apilib.PostHealLegacyUser, bot.NewPostHealLegacyUserEndpoint(svc), botAuth)
	e.POST(apilib.PostBotBreadIncrement, bot.NewPostBreadIncrementEndpoint(svc), botAuth)
	e.GET(apilib.GetBotBreadTotal, bot.NewGetBreadTotalEndpoint(svc), botAuth)
	e.POST(apilib.PostBotLurkMessage, bot.NewPostLurkMessageEndpoint(svc), botAuth)
	e.POST(apilib.PostBotFishGo, bot.NewPostFishGoEndpoint(svc), botAuth)
	e.PUT(apilib.PutBroadcasterState, bot.NewPutChannelState(svc), botAuth)
	e.POST(apilib.PostBotOptOut, bot.NewPostOptOut(svc), botAuth)
	e.POST(apilib.PostBotOptInCheck, bot.NewPostOptInCheck(svc), botAuth)
	e.PUT(apilib.PutCreateNewUser, bot.NewPutNewUser(svc), botAuth)
	e.POST(apilib.PostBotDadRandom, bot.NewPostDadRandomEndpoint(svc), botAuth)
	e.POST(apilib.PostBotDadAdd, bot.NewPostDadAddEndpoint(svc), botAuth)
	e.POST(apilib.PostBotDadRemove, bot.NewPostDadRemoveEndpoint(svc), botAuth)
	e.POST(apilib.PostBotDadUsage, bot.NewPostDadUsage(svc), botAuth)
	e.POST(apilib.PostBotDadIncrement, bot.NewPostDadIncrement(svc), botAuth)
	e.POST(apilib.PostBotUpdateHangmanGameState, bot.NewPostHangmanGameState(svc), botAuth)
	e.GET(apilib.GetBotChannelCommands, bot.NewGetChannelCommands(svc), botAuth)
	e.POST(apilib.PostBotCommandUse, bot.NewPostCommandUse(svc), botAuth)
	e.POST(apilib.PostBotManageChannelCommand, bot.NewPostManageChannelCommand(svc), botAuth)
	e.GET(apilib.GetBotActivities, bot.NewGetActivitiesEndpoint(svc), botAuth)
	e.GET(apilib.GetBotAutoShouters, bot.NewGetAutoShoutChatters(svc), botAuth)
	e.POST(apilib.PostBotAutoShoutIncrement, bot.NewPostAutoShoutIncrement(svc), botAuth)
	e.POST(apilib.PostBotPromoCreate, bot.NewPostPromoCreateEndpoint(svc), botAuth)
	e.GET(apilib.GetBotPromos, bot.NewGetPromosForBotEndpoint(svc), botAuth)
	e.POST(apilib.PostBotPromoEditLast, bot.NewPostPromoEditLastEndpoint(svc), botAuth)
	e.POST(apilib.PostBotPromoDeleteLast, bot.NewPostPromoDeleteLastEndpoint(svc), botAuth)
	e.GET(apilib.GetBotStalkTarget, bot.NewGetStalkTargetEndpoint(svc), botAuth)
	e.POST(apilib.PostBotStalkSet, bot.NewPostStalkSetEndpoint(svc), botAuth)
	e.POST(apilib.PostBotStalkClear, bot.NewPostStalkClearEndpoint(svc), botAuth)
	e.POST(apilib.PostBotStalkLastMessage, bot.NewPostStalkLastMessageEndpoint(svc), botAuth)
	e.GET(apilib.GetBotQuote, bot.NewGetQuoteEndpoint(svc), botAuth)
	e.POST(apilib.PostBotQuoteAdd, bot.NewPostQuoteAddEndpoint(svc), botAuth)
	e.POST(apilib.PostBotQuoteDelete, bot.NewPostQuoteDeleteEndpoint(svc), botAuth)
	e.POST(apilib.PostBotCommandUsage, bot.NewPostCommandUsageEndpoint(svc), botAuth)
	// !slots / !balance / !refill / !top. The spin also relays win/lose to the
	// broadcaster's overlay, so it shares the overlay relay, registry and
	// ingest lock.
	e.POST(apilib.PostBotSlotsSpin, bot.NewPostSlotsSpinEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	e.POST(apilib.PostBotCurrencyBalance, bot.NewPostCurrencyBalanceEndpoint(svc), botAuth)
	e.POST(apilib.PostBotSlotsRefill, bot.NewPostSlotsRefillEndpoint(svc), botAuth)
	e.GET(apilib.GetBotCurrencyTop, bot.NewGetCurrencyTopEndpoint(svc), botAuth)
	// !roulette: same currency as !slots; relays win/loss to the overlay
	// through the same relay, registry and ingest lock.
	e.POST(apilib.PostBotRouletteSpin, bot.NewPostRouletteSpinEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	// !goal (group Bits goal, mods only; the bot checks the role). Create and
	// cancel also relay a "goal" frame to the broadcaster's overlay, so they
	// share the overlay relay, registry and ingest lock. Counting stays with
	// the Bits ingest path; add (!goal add, broadcaster only) counts a manual
	// test add through the same contribution path and goal events.
	e.GET(apilib.GetBotGoal, bot.NewGetGoalStatusEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	e.POST(apilib.PostBotGoalCreate, bot.NewPostGoalCreateEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	e.POST(apilib.PostBotGoalCancel, bot.NewPostGoalCancelEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	e.POST(apilib.PostBotGoalAdd, bot.NewPostGoalAddEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks), botAuth)
	// Overlay chat commands (!b, !nuke, ...), already evaluated by the bot.
	// Pushed to the connected overlay only: no relay service, so nothing is
	// logged to overlay_event or replayed.
	e.POST(apilib.PostBotOverlayCommand, bot.NewPostOverlayCommandEndpoint(overlayRegistry), botAuth)
	// Chat activity level, computed by the bot. Pushed the same live-only way.
	e.POST(apilib.PostBotOverlayActivity, bot.NewPostOverlayActivityEndpoint(overlayRegistry), botAuth)
}
