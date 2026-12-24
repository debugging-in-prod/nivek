package overlay

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaytwitch"
)

// The /api/overlay/twitch/* endpoints let the overlay act on Twitch as its
// broadcaster without holding a Twitch credential. Contract:
// docs/OVERLAY_API.md.
//
// Like the diagnostics upload they are authenticated by the overlay device
// token as a bearer header, not by a dashboard session, so they stay outside
// the JWT middleware. The broadcaster is always the device's owner, never a
// request parameter.

const (
	// twitchRequestTimeout bounds one request, including a token refresh and
	// a retry, below the server's 30 s write timeout.
	twitchRequestTimeout = 25 * time.Second
	// maxTwitchBody bounds a request body; the largest is one chat line.
	maxTwitchBody = 16 << 10
)

// Codes for failures that are this layer's own. The rest come from
// overlaytwitch.
const (
	codeInvalidDeviceToken = "invalid_device_token"
	codeInternal           = "internal_error"
)

// twitchErrorBody is every error these endpoints answer.
type twitchErrorBody struct {
	Error         string `json:"error"`
	Code          string `json:"code"`
	RequiredScope string `json:"required_scope,omitempty"`
}

// deviceAuth is the part of overlayrelay.Service these handlers use.
type deviceAuth interface {
	AuthenticateDevice(token string) (*overlayrelay.Device, error)
}

// twitchStatus maps a service error code to its HTTP status. 401 is reserved
// for the device token, so the overlay can tell "re-pair" from "sign in with
// Twitch again".
var twitchStatus = map[overlaytwitch.Code]int{
	overlaytwitch.CodeInvalidRequest:      http.StatusBadRequest,
	overlaytwitch.CodeRejected:            http.StatusBadRequest,
	overlaytwitch.CodeReauthRequired:      http.StatusForbidden,
	overlaytwitch.CodeMissingScope:        http.StatusForbidden,
	overlaytwitch.CodeForbidden:           http.StatusForbidden,
	overlaytwitch.CodeRewardNotManageable: http.StatusForbidden,
	overlaytwitch.CodeUserNotFound:        http.StatusNotFound,
	overlaytwitch.CodeNotFound:            http.StatusNotFound,
	overlaytwitch.CodeConflict:            http.StatusConflict,
	overlaytwitch.CodeMessageDropped:      http.StatusUnprocessableEntity,
	overlaytwitch.CodeRateLimited:         http.StatusTooManyRequests,
	overlaytwitch.CodeUnavailable:         http.StatusBadGateway,
}

// twitchHandler authenticates the device, runs call for its owner, and writes
// the result or the error as JSON.
func twitchHandler(auth deviceAuth, logger logrus.FieldLogger, call func(ctx context.Context, c echo.Context, userID int) (any, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		unauthorized := func() error {
			c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
			return c.JSON(http.StatusUnauthorized, twitchErrorBody{Error: "unauthorized", Code: codeInvalidDeviceToken})
		}
		token := bearerToken(c.Request().Header.Get(echo.HeaderAuthorization))
		if token == "" {
			return unauthorized()
		}
		device, err := auth.AuthenticateDevice(token)
		if err != nil {
			if errors.Is(err, overlayrelay.ErrDeviceNotFound) {
				return unauthorized()
			}
			logger.Errorf("[OverlayTwitch] authenticate device: %v", err)
			return c.JSON(http.StatusInternalServerError, twitchErrorBody{Error: "internal server error", Code: codeInternal})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), twitchRequestTimeout)
		defer cancel()
		out, err := call(ctx, c, device.UserId)
		if err != nil {
			return twitchFailure(c, logger, device.UserId, err)
		}
		return c.JSON(http.StatusOK, out)
	}
}

func twitchFailure(c echo.Context, logger logrus.FieldLogger, userID int, err error) error {
	var te *overlaytwitch.Error
	if errors.As(err, &te) {
		if status, ok := twitchStatus[te.Code]; ok {
			if status >= http.StatusInternalServerError {
				logger.Warnf("[OverlayTwitch] %s for user %d: %v", c.Path(), userID, err)
			}
			if te.RetryAfter > 0 {
				c.Response().Header().Set(echo.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(te.RetryAfter.Seconds()))))
			}
			return c.JSON(status, twitchErrorBody{Error: te.Message, Code: string(te.Code), RequiredScope: te.Scope})
		}
	}
	logger.Errorf("[OverlayTwitch] %s for user %d: %v", c.Path(), userID, err)
	return c.JSON(http.StatusInternalServerError, twitchErrorBody{Error: "internal server error", Code: codeInternal})
}

func badTwitchRequest(msg string) error {
	return &overlaytwitch.Error{Code: overlaytwitch.CodeInvalidRequest, Message: msg}
}

// readTwitchBody decodes a JSON body strictly, so a misspelt field is an error
// and not a silent no-op. It accepts Godot's JSON.stringify output.
func readTwitchBody(c echo.Context, into any) error {
	body, err := io.ReadAll(io.LimitReader(c.Request().Body, maxTwitchBody+1))
	if err != nil {
		return badTwitchRequest("could not read body")
	}
	if len(body) > maxTwitchBody {
		return badTwitchRequest("body too large")
	}
	if err := decodeStrict(godotJSONCompat(body), into); err != nil {
		return badTwitchRequest("invalid JSON body")
	}
	return nil
}

// NewGetTwitchUserEndpoint looks up one user by ?id= or ?login=.
func NewGetTwitchUserEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return getTwitchUserHandler(relay, twitch, svc.Logger())
}

func getTwitchUserHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		return twitch.GetUser(ctx, userID, c.QueryParam("id"), c.QueryParam("login"))
	})
}

// NewGetTwitchUserColorEndpoint returns the chat color of ?user_id=.
func NewGetTwitchUserColorEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return getTwitchUserColorHandler(relay, twitch, svc.Logger())
}

func getTwitchUserColorHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		return twitch.GetUserColor(ctx, userID, c.QueryParam("user_id"))
	})
}

type twitchStreamsResponse struct {
	Streams []overlaytwitch.Stream `json:"streams"`
}

// NewGetTwitchStreamsEndpoint returns the live streams among the repeated
// ?user_id= parameters.
func NewGetTwitchStreamsEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return getTwitchStreamsHandler(relay, twitch, svc.Logger())
}

func getTwitchStreamsHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		streams, err := twitch.GetLiveStreams(ctx, userID, c.QueryParams()["user_id"])
		return twitchStreamsResponse{Streams: streams}, err
	})
}

type twitchChatRequest struct {
	Message string `json:"message"`
	// BroadcasterID is whose chat to post in; empty is the overlay owner's.
	BroadcasterID string `json:"broadcaster_id"`
}

// NewPostTwitchChatEndpoint posts a chat message as the broadcaster.
func NewPostTwitchChatEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return postTwitchChatHandler(relay, twitch, svc.Logger())
}

func postTwitchChatHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in twitchChatRequest
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		return twitch.SendChat(ctx, userID, in.Message, in.BroadcasterID)
	})
}

type twitchAnnouncementRequest struct {
	Message string `json:"message"`
	Color   string `json:"color"`
}

// NewPostTwitchAnnouncementEndpoint posts an announcement in the broadcaster's
// own chat.
func NewPostTwitchAnnouncementEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return postTwitchAnnouncementHandler(relay, twitch, svc.Logger())
}

func postTwitchAnnouncementHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in twitchAnnouncementRequest
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		return twitch.SendAnnouncement(ctx, userID, in.Message, in.Color)
	})
}

// twitchTarget names the other broadcaster of a shoutout or raid. It is also
// the shoutout response.
type twitchTarget struct {
	ToBroadcasterID string `json:"to_broadcaster_id"`
}

// NewPostTwitchShoutoutEndpoint sends a Twitch shoutout.
func NewPostTwitchShoutoutEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return postTwitchShoutoutHandler(relay, twitch, svc.Logger())
}

func postTwitchShoutoutHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in twitchTarget
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		return in, twitch.SendShoutout(ctx, userID, in.ToBroadcasterID)
	})
}

// NewPostTwitchRaidEndpoint starts a raid.
func NewPostTwitchRaidEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return postTwitchRaidHandler(relay, twitch, svc.Logger())
}

func postTwitchRaidHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in twitchTarget
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		return twitch.StartRaid(ctx, userID, in.ToBroadcasterID)
	})
}

// twitchChannel is the PUT channel request and response.
type twitchChannel struct {
	Title string `json:"title"`
}

// NewPutTwitchChannelEndpoint changes the stream title.
func NewPutTwitchChannelEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return putTwitchChannelHandler(relay, twitch, svc.Logger())
}

func putTwitchChannelHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in twitchChannel
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		title, err := twitch.SetTitle(ctx, userID, in.Title)
		return twitchChannel{Title: title}, err
	})
}

type twitchRewardsResponse struct {
	Rewards []overlaytwitch.Reward `json:"rewards"`
}

// NewGetTwitchRewardsEndpoint lists the custom channel point rewards.
func NewGetTwitchRewardsEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return getTwitchRewardsHandler(relay, twitch, svc.Logger())
}

func getTwitchRewardsHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		onlyManageable := false
		switch c.QueryParam("only_manageable") {
		case "", "false":
		case "true":
			onlyManageable = true
		default:
			return nil, badTwitchRequest("only_manageable must be true or false")
		}
		rewards, err := twitch.ListRewards(ctx, userID, onlyManageable)
		return twitchRewardsResponse{Rewards: rewards}, err
	})
}

// NewPutTwitchRewardEndpoint enables, disables or renames one reward.
func NewPutTwitchRewardEndpoint(svc nivek.NivekService, relay overlayrelay.Service, twitch overlaytwitch.NivekOverlayTwitchService) echo.HandlerFunc {
	return putTwitchRewardHandler(relay, twitch, svc.Logger())
}

func putTwitchRewardHandler(auth deviceAuth, twitch overlaytwitch.NivekOverlayTwitchService, logger logrus.FieldLogger) echo.HandlerFunc {
	return twitchHandler(auth, logger, func(ctx context.Context, c echo.Context, userID int) (any, error) {
		var in overlaytwitch.RewardUpdate
		if err := readTwitchBody(c, &in); err != nil {
			return nil, err
		}
		return twitch.UpdateReward(ctx, userID, c.Param("id"), in)
	})
}
