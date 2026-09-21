package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/hivemind/backend/config"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

func get(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestWellKnown_ServedOnlyWhenConfigured(t *testing.T) {
	mux := http.NewServeMux()
	registerWellKnown(mux, config.Config{AndroidPackage: "app.hivemind.hivemind"})
	for _, p := range []string{"/.well-known/assetlinks.json", "/.well-known/apple-app-site-association", "/terms", "/privacy"} {
		if get(t, mux, p).Code != http.StatusNotFound {
			t.Errorf("%s must 404 until configured (a wrong file would silently break links)", p)
		}
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "terms.html"), []byte("<h1>Terms</h1>"), 0o644)
	mux = http.NewServeMux()
	registerWellKnown(mux, config.Config{AndroidPackage: "app.hivemind.hivemind", AndroidCertSHA256: " ab:cd:ef , 12:34 ", AppleTeamID: "TEAM123456", AppleBundleID: "app.hivemind.hivemind", LegalDir: dir})

	al := get(t, mux, "/.well-known/assetlinks.json")
	if al.Code != 200 || !strings.Contains(al.Body.String(), `"AB:CD:EF"`) || !strings.Contains(al.Body.String(), "app.hivemind.hivemind") || al.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("assetlinks: %d %s", al.Code, al.Body.String())
	}
	aasa := get(t, mux, "/.well-known/apple-app-site-association")
	if aasa.Code != 200 || !strings.Contains(aasa.Body.String(), "TEAM123456.app.hivemind.hivemind") || !strings.Contains(aasa.Body.String(), "/plans/*") {
		t.Fatalf("aasa: %d %s", aasa.Code, aasa.Body.String())
	}
	if terms := get(t, mux, "/terms"); terms.Code != 200 || !strings.Contains(terms.Body.String(), "Terms") {
		t.Fatalf("terms: %d", terms.Code)
	}
	if get(t, mux, "/privacy").Code != 404 {
		t.Fatal("a page that isn't there is a 404")
	}
}

func TestAppConfig_ServesTheLaunchSwitchesUncached(t *testing.T) {
	mux := http.NewServeMux()
	registerAppConfig(mux, config.Config{MinAppVersion: "1.4.0", MaintenanceMessage: "Back at 6 pm"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/app-config", nil))
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(rec.Body.String(), `"min_version":"1.4.0"`) || !strings.Contains(rec.Body.String(), "Back at 6 pm") {
		t.Fatalf("unexpected response: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

func TestMetrics_ClosedWithoutATokenAndProtectedWithOne(t *testing.T) {
	off := http.NewServeMux()
	registerMetrics(off, config.Config{})
	if rec := get(t, off, "/metrics"); rec.Code != 404 {
		t.Fatalf("no METRICS_TOKEN: the endpoint must not exist, got %d", rec.Code)
	}
	on := http.NewServeMux()
	registerMetrics(on, config.Config{MetricsToken: "s3cret-token"})
	if rec := get(t, on, "/metrics"); rec.Code != 401 {
		t.Fatalf("without the token: %d", rec.Code)
	}
	grpcmiddleware.MetricsUnaryInterceptor()(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x.Y/Z"}, func(context.Context, any) (any, error) { return nil, nil })
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.Header.Set("Authorization", "Bearer s3cret-token")
	rec := httptest.NewRecorder()
	on.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "hivemind_grpc_requests_total") {
		t.Fatalf("with the token: %d %.100s", rec.Code, rec.Body)
	}
}
