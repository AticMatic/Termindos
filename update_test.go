package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdateCheck(t *testing.T) {
	c := start(t).login()
	defer func(v string) { version = v }(version)
	calls, location := 0, "/login"
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	defer gh.Close()
	c.app.releases.url = gh.URL

	version = "dev"
	if out := c.want(200, "GET", "/api/update", nil); !strings.Contains(out, `"version":""`) || calls != 0 {
		t.Fatal(out, calls)
	}
	version = "0.5.0"
	c.want(502, "GET", "/api/update", nil) // a failure is not remembered
	location = "https://github.com/AticMatic/Termindos/releases/tag/v0.6.0"
	for range 2 {
		if out := c.want(200, "GET", "/api/update", nil); !strings.Contains(out, `"version":"0.6.0"`) {
			t.Fatal(out)
		}
	}
	if calls != 2 {
		t.Errorf("asked GitHub %d times, want 2", calls)
	}
	version = "0.6.0"
	if out := c.want(200, "GET", "/api/update", nil); !strings.Contains(out, `"version":""`) {
		t.Fatal(out)
	}
}
