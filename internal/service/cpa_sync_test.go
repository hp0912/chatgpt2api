package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

type cpaTestTransport func(*http.Request) (*http.Response, error)

func (f cpaTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cpaTestTLS struct {
	tlsclient.HttpClient
	do func(*fhttp.Request) (*fhttp.Response, error)
}

func (c cpaTestTLS) Do(r *fhttp.Request) (*fhttp.Response, error) { return c.do(r) }

func cpaTestToken(email, version string) string {
	payload, _ := json.Marshal(map[string]any{"client_id": codexClientID, "exp": time.Now().Add(-time.Hour).Unix(), "version": version, "https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "plus", "chatgpt_account_id": "account"}, "https://api.openai.com/profile": map[string]any{"email": email}})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}
func cpaTestService(t *testing.T) (*AccountService, *SourceService, repository.CPA) {
	t.Helper()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	proxy := NewProxyService(&config.Config{Account: config.AccountSettings{AutoRemoveInvalid: true, RefreshIntervalMinute: 5}})
	proxy.tlsClient["|300"] = cpaTestTLS{do: func(r *fhttp.Request) (*fhttp.Response, error) {
		if r.URL.Path != "/backend-api/conversation/init" {
			return nil, fmt.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		return &fhttp.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"limits_progress":[{"feature_name":"image_gen","remaining":5}]}`))}, nil
	}}
	accounts := NewAccountService(repo, proxy)
	sources := NewSourceService(repo, accounts, proxy)
	pool := repository.CPA{ID: "pool", Name: "CPA", BaseURL: "https://cpa.example", SecretKey: "test-key"}
	if err := repo.SaveCPA(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return accounts, sources, pool
}
func cpaTestResponse(status int, value any) *http.Response {
	body, _ := json.Marshal(value)
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body)))}
}

func TestCPAImportAndRotationKeepTokensAndAccountState(t *testing.T) {
	accounts, sources, pool := cpaTestService(t)
	ctx := context.Background()
	token := cpaTestToken("a@example.com", "first")
	calls := 0
	accounts.proxy.clients[""] = &http.Client{Transport: cpaTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "cpa.example" || r.URL.Path != "/v0/management/auth-files/download" || r.URL.Query().Get("name") != "a + b.json" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected CPA request: %s", r.URL)
		}
		return cpaTestResponse(200, map[string]any{"access_token": token, "refresh_token": "refresh-" + fmt.Sprint(calls), "id_token": "id-" + fmt.Sprint(calls)}), nil
	})}
	sources.runCPAImport(pool, []string{"a + b.json"})
	item, err := accounts.repo.AccountByEmail(ctx, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if item.RefreshToken != "refresh-1" || item.IDToken != "id-1" || item.CPAPoolID != pool.ID || item.CPAFileName != "a + b.json" || item.LastCPASyncAt == nil {
		t.Fatal("CPA import did not persist full credentials and source")
	}
	if calls != 1 {
		t.Fatalf("import unexpectedly refreshed credentials: %d calls", calls)
	}
	if _, err := accounts.repo.UpdateAccount(ctx, "a@example.com", map[string]any{"success": 7, "fail": 2, "image_inflight": 1}); err != nil {
		t.Fatal(err)
	}
	token = cpaTestToken("a@example.com", "second")
	if got, err := accounts.RefreshToken(ctx, item.AccessToken, true); err != nil || got != token {
		t.Fatalf("sync failed: %v", err)
	}
	updated, err := accounts.Account(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != item.ID || updated.Success != 7 || updated.Fail != 2 || updated.ImageInflight != 1 || updated.RefreshToken != "refresh-2" || updated.IDToken != "id-2" || updated.LastRefreshAt != nil {
		t.Fatal("rotation lost account state or used local refresh")
	}
	if _, err := accounts.RefreshToken(ctx, token, false); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("sync interval ignored: %d calls", calls)
	}
	// Reimport after CPA rotates again updates the existing email instead of creating a duplicate.
	token = cpaTestToken("a@example.com", "third")
	sources.runCPAImport(pool, []string{"a + b.json"})
	items, err := accounts.repo.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].AccessToken != token || items[0].ImageInflight != 1 || items[0].Success != 7 {
		t.Fatal("reimport did not preserve account identity and state")
	}
}

func TestCPAForceRefreshNeverFallsBackToOAuth(t *testing.T) {
	for _, mode := range []string{"missing_pool", "partial_source", "http_error", "bad_json", "missing_access_token", "wrong_email"} {
		t.Run(mode, func(t *testing.T) {
			accounts, _, pool := cpaTestService(t)
			ctx := context.Background()
			item := repository.Account{AccessToken: cpaTestToken("a@example.com", "old"), RefreshToken: "refresh", CPAPoolID: pool.ID, CPAFileName: "account.json", Status: "正常"}
			if err := applyTokenClaims(&item); err != nil {
				t.Fatal(err)
			}
			if mode == "missing_pool" {
				if err := accounts.repo.DeleteCPA(ctx, pool.ID); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "partial_source" {
				item.CPAPoolID = ""
			}
			if _, _, err := accounts.repo.SaveAccounts(ctx, []repository.Account{item}); err != nil {
				t.Fatal(err)
			}
			var oauthCalls atomic.Int32
			accounts.proxy.clients[""] = &http.Client{Transport: cpaTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "cpa.example" {
					oauthCalls.Add(1)
					return nil, fmt.Errorf("OAuth must not be used")
				}
				switch mode {
				case "http_error":
					return cpaTestResponse(503, map[string]any{}), nil
				case "bad_json":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("not json"))}, nil
				case "missing_access_token":
					return cpaTestResponse(200, map[string]any{"refresh_token": "new"}), nil
				default:
					return cpaTestResponse(200, map[string]any{"access_token": cpaTestToken("other@example.com", "wrong")}), nil
				}
			})}
			got, err := accounts.RefreshToken(ctx, item.AccessToken, true)
			if err == nil || got != item.AccessToken || oauthCalls.Load() != 0 {
				t.Fatalf("unsafe fallback or missing error: %v", err)
			}
			accounts.RemoveInvalid(ctx, item.AccessToken)
			saved, err := accounts.Account(ctx, item.AccessToken)
			if err != nil || saved.Status != "异常" || saved.RefreshToken != "refresh" || saved.LastError == nil {
				t.Fatal("CPA failure lost the account or its diagnostics")
			}
		})
	}
}

func TestCPAScheduledSyncRecoversAbnormalButSkipsDisabled(t *testing.T) {
	accounts, _, pool := cpaTestService(t)
	ctx := context.Background()
	for _, status := range []string{"异常", "禁用"} {
		item := repository.Account{AccessToken: cpaTestToken(status+"@example.com", "old"), RefreshToken: "refresh", CPAPoolID: pool.ID, CPAFileName: status + ".json", Status: status}
		if err := applyTokenClaims(&item); err != nil {
			t.Fatal(err)
		}
		if _, _, err := accounts.repo.SaveAccounts(ctx, []repository.Account{item}); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	accounts.proxy.clients[""] = &http.Client{Transport: cpaTestTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Host != "cpa.example" || r.URL.Query().Get("name") != "异常.json" {
			return nil, fmt.Errorf("unexpected refresh: %s", r.URL)
		}
		return cpaTestResponse(200, map[string]any{"access_token": cpaTestToken("异常@example.com", "new"), "refresh_token": "rotated"}), nil
	})}
	if err := accounts.RefreshScheduled(ctx); err != nil {
		t.Fatal(err)
	}
	recovered, err := accounts.repo.AccountByEmail(ctx, "异常@example.com")
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := accounts.repo.AccountByEmail(ctx, "禁用@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || recovered.Status != "正常" || recovered.RefreshToken != "rotated" || disabled.LastCPASyncAt != nil {
		t.Fatalf("scheduled CPA recovery failed; calls=%d", calls.Load())
	}
}

func TestLocalAccountStillUsesOAuthRefresh(t *testing.T) {
	accounts, _, _ := cpaTestService(t)
	ctx := context.Background()
	item := repository.Account{AccessToken: cpaTestToken("local@example.com", "old"), RefreshToken: "refresh"}
	if err := applyTokenClaims(&item); err != nil {
		t.Fatal(err)
	}
	if _, _, err := accounts.repo.SaveAccounts(ctx, []repository.Account{item}); err != nil {
		t.Fatal(err)
	}
	updated := cpaTestToken("local@example.com", "new")
	calls := 0
	accounts.proxy.clients[""] = &http.Client{Transport: cpaTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != openAIAuthBase+"/oauth/token" {
			t.Errorf("unexpected local refresh URL: %s", r.URL)
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("refresh_token") != "refresh" {
			t.Error("missing refresh token")
		}
		return cpaTestResponse(200, map[string]any{"access_token": updated, "refresh_token": "new-refresh", "id_token": "new-id"}), nil
	})}
	if got, err := accounts.RefreshToken(ctx, item.AccessToken, false); err != nil || got != updated {
		t.Fatalf("local refresh failed: %v", err)
	}
	saved, err := accounts.Account(ctx, updated)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || saved.RefreshToken != "new-refresh" || saved.IDToken != "new-id" || saved.LastRefreshAt == nil {
		t.Fatal("local OAuth refresh regressed")
	}
}
