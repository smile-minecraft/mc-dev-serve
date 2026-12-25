package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

func TestClientHealthAndInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case api.HealthPath:
			_ = json.NewEncoder(w).Encode(api.HealthResponse{
				Status:  api.StatusOK,
				Version: "1.2.3",
				Mounts: api.Mounts{
					Cache: api.MountStatus{Path: "/cache", Exists: true, Writable: true},
					Work:  api.MountStatus{Path: "/work", Exists: true, Writable: true, IsTmpfs: true},
				},
			})
		case api.InfoPath:
			_ = json.NewEncoder(w).Encode(api.InfoResponse{
				Version:  "1.2.3",
				Addr:     ":7777",
				CacheDir: "/cache",
				WorkDir:  "/work",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(srv.URL + "/")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.BaseURL() != srv.URL {
		t.Fatalf("BaseURL = %q, want %q", c.BaseURL(), srv.URL)
	}

	health, err := c.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Status != api.StatusOK || health.Version != "1.2.3" || !health.Mounts.Work.IsTmpfs {
		t.Fatalf("unexpected health: %+v", health)
	}

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Version != "1.2.3" || info.CacheDir != "/cache" {
		t.Fatalf("unexpected info: %+v", info)
	}
}

func TestClientNon200Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "unavailable", Message: "starting up"})
	}))
	defer srv.Close()

	c, err := New(srv.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.Health(context.Background())
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *client.Error, got %v", err)
	}
	if apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Code != "unavailable" || apiErr.Message != "starting up" {
		t.Fatalf("unexpected error: %+v", apiErr)
	}
	if !strings.Contains(apiErr.Error(), "starting up") {
		t.Fatalf("error string missing message: %q", apiErr.Error())
	}
}

func TestClientConnectionFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	c, err := New(url)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Health(context.Background()); err == nil {
		t.Fatal("expected connection error")
	}
}

func TestClientEnvURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.HealthResponse{Status: api.StatusOK})
	}))
	defer srv.Close()

	t.Setenv(EnvURL, srv.URL)
	c, err := New("")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.BaseURL() != srv.URL {
		t.Fatalf("BaseURL = %q, want %q", c.BaseURL(), srv.URL)
	}
	health, err := c.Health(context.Background())
	if err != nil || health.Status != api.StatusOK {
		t.Fatalf("Health = %+v, %v", health, err)
	}
}
