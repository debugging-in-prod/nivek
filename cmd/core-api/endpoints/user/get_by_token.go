package user

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// profileResponse is the user plus which optional dashboard features are on.
type profileResponse struct {
	*userlib.User
	// GreetingEnabled tells the dashboard to fetch the personalised greeting.
	// Left out when off, so the dashboard makes no extra request.
	GreetingEnabled bool `json:"greeting_enabled,omitempty"`
}

// NewGetProfileEndpoint returns the user already resolved by JWT middleware.
// It deliberately does not parse the token a second time.
func NewGetProfileEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	cfg, _ := svc.CustomConfig().(coreconfig.CoreAPIConfig)
	return getProfileHandler(cfg.GreetingLLM().Enabled)
}

func getProfileHandler(greetingEnabled bool) echo.HandlerFunc {
	return func(c echo.Context) error {
		userData, ok := c.Get("user").(*userlib.User)
		if !ok || userData == nil {
			return echo.NewHTTPError(http.StatusUnauthorized, "missing authenticated user")
		}
		c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
		return c.JSON(http.StatusOK, profileResponse{User: userData, GreetingEnabled: greetingEnabled})
	}
}
