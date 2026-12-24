package overlay

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/utilities"
)

// downloadFilename is the name the browser saves the build as, independent of
// whatever path OVERLAY_DOWNLOAD_PATH points at on disk.
const downloadFilename = "RidiculousStream-windows.zip"

// NewDownloadEndpoint serves the overlay build to any signed-in user. It sits
// behind the session-JWT middleware, so every download is tied to a real account
// (the same ones that mint device tokens) and logged.
//
// Returns 404 when OVERLAY_DOWNLOAD_PATH is unset or the build can't be read, so
// a deployment without a build simply has nothing to download.
func NewDownloadEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	return func(c echo.Context) error {
		account, err := utilities.GetUserFromContext(c, svc.Logger())
		if err != nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}

		cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig)
		if !ok || !cfg.OverlayDownloadEnabled() {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
		}

		// Check the file before claiming success, so a bad mount or path is a clear
		// error (logged with the cause) rather than a zero-byte download.
		path := cfg.OverlayDownloadPath
		size, err := readableFileSize(path)
		if err != nil {
			svc.Logger().Errorf("overlay download: build not readable at %q: %v", path, err)
			return c.JSON(http.StatusNotFound, map[string]string{"error": "build not available"})
		}

		svc.Logger().Infof("overlay download: user=%d served %s (%d bytes)", account.Id, filepath.Base(path), size)
		// Attachment sets Content-Disposition so the browser saves under a stable
		// name, and streams via ServeContent (range/resume) for the ~50MB file.
		return c.Attachment(path, downloadFilename)
	}
}

// readableFileSize opens path, so missing permissions are caught as well as a
// missing file, and returns its size.
func readableFileSize(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("not a regular file")
	}
	return info.Size(), nil
}
