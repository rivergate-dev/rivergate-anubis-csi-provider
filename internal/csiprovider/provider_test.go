package csiprovider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	providerapi "sigs.k8s.io/secrets-store-csi-driver/provider/v1alpha1"
)

func TestParseMountConfigUsesAudienceBoundPodToken(t *testing.T) {
	attributes := map[string]any{
		"clusterID": "prod-cluster", "organization": "acme", "project": "payments", "environment": "prod",
		"objects": `[{"secret":"db-password","fileName":"password"}]`,
		serviceAccountTokensKey: map[string]any{
			"rivergate": map[string]string{"token": "right-token"},
			"other":     map[string]string{"token": "wrong-token"},
		},
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseMountConfig(string(encoded), "rivergate")
	if err != nil {
		t.Fatal(err)
	}
	if got.Token != "right-token" || got.ClusterID != "prod-cluster" || len(got.Objects) != 1 || got.Objects[0].FileName != "password" {
		t.Fatalf("parsed mount config = %#v", got)
	}
}

func TestParseMountConfigRejectsMissingTokenAndUnsafeFilename(t *testing.T) {
	base := map[string]any{
		"clusterID": "cluster", "organization": "org", "project": "project", "environment": "prod",
		"objects": `[{"secret":"secret","fileName":"../outside"}]`,
	}
	encoded, _ := json.Marshal(base)
	if _, err := parseMountConfig(string(encoded), "rivergate"); err == nil {
		t.Fatal("missing per-pod token was accepted")
	}
	base[serviceAccountTokensKey] = map[string]any{"rivergate": map[string]string{"token": "jwt"}}
	encoded, _ = json.Marshal(base)
	if _, err := parseMountConfig(string(encoded), "rivergate"); err == nil {
		t.Fatal("path traversal filename was accepted")
	}
}

func TestRequestedFileModeUsesCSIFilePermission(t *testing.T) {
	if mode, err := requestedFileMode(""); err != nil || mode != 0444 {
		t.Fatalf("default file mode = %d, err = %v", mode, err)
	}
	if mode, err := requestedFileMode("256"); err != nil || mode != 0400 {
		t.Fatalf("CSI file mode = %d, err = %v", mode, err)
	}
	if _, err := requestedFileMode("512"); err == nil {
		t.Fatal("invalid CSI file mode was accepted")
	}
}

func TestMountExchangesPodTokenAndReturnsSecretFiles(t *testing.T) {
	const secretValue = "mounted-value"
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		statusCode := http.StatusOK
		body := ""
		switch r.URL.Path {
		case "/auth/workload/token-exchange":
			var request map[string]string
			if json.NewDecoder(r.Body).Decode(&request) != nil || request["cluster_id"] != "test-cluster" || request["service_account_token"] != "pod-jwt" {
				statusCode = http.StatusBadRequest
				body = `{"error":{"code":"bad_request"}}`
				break
			}
			encoded, _ := json.Marshal(map[string]any{
				"access_token": "rivergate-token", "token_type": "Bearer", "expires_in": 300,
				"expires_at": time.Now().Add(5 * time.Minute).UTC(),
			})
			body = string(encoded)
		case "/api/v1/organizations/acme/projects/payments/environments/prod/secrets/password":
			if r.Header.Get("Authorization") != "Bearer rivergate-token" {
				statusCode = http.StatusUnauthorized
				body = `{"error":{"code":"unauthorized"}}`
				break
			}
			body = `{"version":4}`
		case "/api/v1/organizations/acme/projects/payments/environments/prod/secrets/password/versions/4":
			if r.Header.Get("Authorization") != "Bearer rivergate-token" {
				statusCode = http.StatusUnauthorized
				body = `{"error":{"code":"unauthorized"}}`
				break
			}
			encoded, _ := json.Marshal(map[string]string{"value": secretValue})
			body = string(encoded)
		default:
			statusCode = http.StatusNotFound
		}
		return &http.Response{
			StatusCode: statusCode,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})
	provider, err := New(Config{ServerURL: "http://127.0.0.1", Audience: "rivergate", Name: "rivergate-anubis", Version: "0.1.0", HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	attributes := map[string]any{
		"clusterID": "test-cluster", "organization": "acme", "project": "payments", "environment": "prod",
		"objects":               `[{"secret":"password","fileName":"db-password"}]`,
		serviceAccountTokensKey: map[string]any{"rivergate": map[string]string{"token": "pod-jwt"}},
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Mount(context.Background(), &providerapi.MountRequest{Attributes: string(encoded), Permission: "256"})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Files) != 1 || string(response.Files[0].Contents) != secretValue || response.Files[0].Path != "db-password" || response.Files[0].Mode != 0400 {
		t.Fatalf("mounted file = %#v", response.Files)
	}
	if len(response.ObjectVersion) != 1 || response.ObjectVersion[0].Version != "4" {
		t.Fatalf("mounted version = %#v", response.ObjectVersion)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMountRejectsInvalidRequestWithoutLeakingDetails(t *testing.T) {
	provider, err := New(Config{ServerURL: "https://rivergate.example.com", Audience: "rivergate", Name: "rivergate-anubis", Version: "0.1.0", HTTPClient: http.DefaultClient})
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.Mount(context.Background(), &providerapi.MountRequest{Attributes: "{}"})
	if status.Code(err) != codes.InvalidArgument || status.Convert(err).Message() != "mount configuration is invalid" {
		t.Fatalf("mount error = %v", err)
	}
}
