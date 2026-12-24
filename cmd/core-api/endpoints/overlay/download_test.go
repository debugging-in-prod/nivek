package overlay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// downloadNivek is a NivekService with only a logger and core-api config. Any
// other method panics via the nil embedded interface.
type downloadNivek struct {
	nivek.NivekService
	logger *logrus.Logger
	cfg    coreconfig.CoreAPIConfig
}

func (s downloadNivek) Logger() *logrus.Logger { return s.logger }
func (s downloadNivek) CustomConfig() any      { return s.cfg }

func newDownloadNivek(path string) downloadNivek {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	return downloadNivek{logger: logger, cfg: coreconfig.CoreAPIConfig{OverlayDownloadPath: path}}
}

const buildContents = "fake overlay build"

func writeBuild(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "build.zip")
	if err := os.WriteFile(path, []byte(buildContents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func getDownload(t *testing.T, path string, user *userlib.User) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/overlay/download", nil), rec)
	if user != nil {
		c.Set("user", user)
	}
	if err := NewDownloadEndpoint(newDownloadNivek(path))(c); err != nil {
		t.Fatalf("handler error: %v", err)
	}
	return rec
}

func TestDownloadServesAnySignedInUser(t *testing.T) {
	// Still set in production; must have no effect on who can download.
	t.Setenv("OVERLAY_DOWNLOAD_ALLOWLIST", "someone_else")
	path := writeBuild(t)
	login := "random_streamer"
	for name, user := range map[string]*userlib.User{
		"with a login":    {Id: 7, TwitchLogin: &login},
		"without a login": {Id: 8},
	} {
		rec := getDownload(t, path, user)
		if rec.Code != http.StatusOK || rec.Body.String() != buildContents {
			t.Errorf("%s: got %d %q", name, rec.Code, rec.Body.String())
		}
		if cd := rec.Header().Get(echo.HeaderContentDisposition); !strings.Contains(cd, downloadFilename) {
			t.Errorf("%s: Content-Disposition = %q", name, cd)
		}
	}
}

func TestDownloadRejectsMissingUser(t *testing.T) {
	if rec := getDownload(t, writeBuild(t), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

// Through the real session middleware, as routes/register.go wires it.
func TestDownloadRequiresSession(t *testing.T) {
	t.Setenv("JWT_SECRET", strings.Repeat("test-only-", 7))
	svc := newDownloadNivek(writeBuild(t))
	e := echo.New()
	e.GET("/overlay/download", NewDownloadEndpoint(svc), nivekmiddleware.NewJWTMiddleware(svc).Middleware())

	for name, header := range map[string]string{"no session": "", "bad token": "Bearer nope"} {
		req := httptest.NewRequest(http.MethodGet, "/overlay/download", nil)
		if header != "" {
			req.Header.Set(echo.HeaderAuthorization, header)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, rec.Code)
		}
	}
}

func TestDownloadNotFoundWithoutReadableBuild(t *testing.T) {
	for name, path := range map[string]string{
		"unset":     "",
		"missing":   filepath.Join(t.TempDir(), "nope.zip"),
		"directory": t.TempDir(),
	} {
		if rec := getDownload(t, path, &userlib.User{Id: 7}); rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", name, rec.Code)
		}
	}
}
