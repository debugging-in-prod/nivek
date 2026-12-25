package greeting

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// All digits, so that a JSON number can echo it into a decode error.
const testAPIKey = "1234567890123"

func TestCompleteSendsAPIKeyOnlyWhenSet(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		key  string
		want []string
	}{
		"set":   {testAPIKey, []string{"Bearer " + testAPIKey}},
		"empty": {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Values("Authorization")
				fmt.Fprint(w, `{"choices":[{"message":{"content":"Hi"}}]}`)
			}))
			defer srv.Close()

			reply, err := NewLLMClient(srv.URL, "m", tc.key, 5*time.Second).Complete(context.Background(), "s", "u")
			if err != nil || reply != "Hi" {
				t.Fatalf("Complete = %q, %v", reply, err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompleteErrorsNeverContainAPIKey(t *testing.T) {
	t.Parallel()
	// raw writes a response the HTTP client can't parse.
	raw := func(response string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			fmt.Fprint(conn, response)
		}
	}
	for name, tc := range map[string]struct {
		key     string
		handler http.HandlerFunc
		want    string // proves the intended error path ran
	}{
		"rejected, key in body": {testAPIKey, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "invalid key: "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		}, "status 401"},
		"key in mistyped json": {testAPIKey, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"choices":%s}`, testAPIKey)
		}, "decode response"},
		"key in invalid json": {testAPIKey, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "Bearer "+testAPIKey)
		}, "decode response"},
		"key in malformed status line": {testAPIKey, raw("Bearer " + testAPIKey + "\r\n\r\n"), "[redacted]"},
		"key in redirect": {testAPIKey, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "bad://host/"+testAPIKey)
			w.WriteHeader(http.StatusFound)
		}, "[redacted]"},
		"key not valid in a header": {"line\nbreak", func(http.ResponseWriter, *http.Request) {}, "invalid header"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			_, err := NewLLMClient(srv.URL, "m", tc.key, 5*time.Second).Complete(context.Background(), "s", "u")
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), tc.key) {
				t.Errorf("error contains the key: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}
