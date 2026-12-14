package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// samlConfigValues 관리용 role·provider 에 키·값을 더한 Config 값
func samlConfigValues(kv ...string) map[string]string {
	m := map[string]string{"role_arn": testMgmtRoleArn, "saml_provider_arn": testSamlProvider}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// ---- 교환 ----

// fakeTokenKeycloak secret 조회·토큰·교환·logout 을 흉내 낸다
type fakeTokenKeycloak struct {
	mu                                              sync.Mutex
	secret                                          string
	exchangeStatus, logoutStatus                    int
	noRefresh, dropExchange, redirect, rejectTokens bool
	assertion                                       string
	secretReads, tokens, exchanges, logouts         int
	audience                                        string
	// exchangeDelay 교환 응답을 늦춘다 (서버를 시작하기 전에만 정한다). 기다리는 동안 다른 요청은 막지 않는다
	exchangeDelay time.Duration
}

func (f *fakeTokenKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if f.exchangeDelay > 0 && r.Form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:token-exchange" {
		time.Sleep(f.exchangeDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error_description":"` + testKcSecretMarker + `"}`))
	}
	_ = r.ParseForm()
	switch {
	case strings.HasPrefix(r.URL.Path, "/realms/master/"), r.Form.Get("client_id") == "admin-cli":
		_, _ = w.Write([]byte(`{"access_token":"admin","expires_in":60}`))
	case r.URL.Path == "/admin/realms/saml-test/clients":
		_, _ = fmt.Fprintf(w, `[{"id":"c1","clientId":%q}]`, r.URL.Query().Get("clientId"))
	case strings.HasSuffix(r.URL.Path, "/client-secret"):
		f.secretReads++
		_, _ = fmt.Fprintf(w, `{"type":"secret","value":%q}`, f.secret)
	case r.Form.Get("client_secret") != f.secret || (f.rejectTokens && strings.HasSuffix(r.URL.Path, "/token")):
		fail(http.StatusUnauthorized)
	case strings.HasSuffix(r.URL.Path, "/logout"):
		f.logouts++
		if f.logoutStatus != 0 {
			fail(f.logoutStatus)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Form.Get("grant_type") == "client_credentials":
		if f.redirect {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		f.tokens++
		if f.noRefresh {
			_, _ = w.Write([]byte(`{"access_token":"AT-MARKER"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"AT-MARKER","refresh_token":"RT-MARKER"}`))
	case strings.HasSuffix(r.URL.Path, "/token"):
		f.exchanges++
		f.audience = r.Form.Get("audience")
		if f.dropExchange {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		if f.exchangeStatus != 0 {
			fail(f.exchangeStatus)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q}`, base64.RawURLEncoding.EncodeToString([]byte(f.assertion)))
	default:
		fail(http.StatusTeapot)
	}
}

const testAssertion = `<saml:Assertion><saml:SubjectConfirmationData Recipient="https://signin.aws.amazon.com/saml"/></saml:Assertion>`

func useFakeTokenKeycloak(t *testing.T, f *fakeTokenKeycloak) *keycloakSamlIssuer {
	t.Helper()
	if f.secret == "" {
		f.secret = "CS-MARKER-1"
	}
	if f.assertion == "" {
		f.assertion = testAssertion
	}
	srv := httptest.NewServer(f)
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: "saml-test", Host: srv.URL, Client: gocloak.NewClient(srv.URL)}
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN", "admin")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD", "pw")
	return &keycloakSamlIssuer{secrets: map[string]string{}}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func assertNoSensitive(t *testing.T, s string) {
	t.Helper()
	for _, v := range []string{testKcSecretMarker, "AT-MARKER", "RT-MARKER", "CS-MARKER", "client_secret"} {
		assert.NotContains(t, s, v)
	}
}

func TestSamlIssuer_SuccessReusesSecretAndLogsOut(t *testing.T) {
	f := &fakeTokenKeycloak{}
	issuer := useFakeTokenKeycloak(t, f)
	for i := 0; i < 2; i++ {
		resp, err := issuer.Issue(context.Background(), SamlExchangeClientManagement, defaultManagementSamlClient)
		require.NoError(t, err)
		xml, err := base64.StdEncoding.DecodeString(resp)
		require.NoError(t, err)
		assert.Contains(t, string(xml), testAssertion)
	}
	assert.Equal(t, defaultManagementSamlClient, f.audience)
	assert.Equal(t, []int{1, 2, 2, 2}, []int{f.secretReads, f.tokens, f.exchanges, f.logouts}, "secret 만 다시 쓰고 assertion 은 매번 새로 받는다")
}

func TestSamlIssuer_RereadsSecretOnceOn401(t *testing.T) {
	f := &fakeTokenKeycloak{secret: "CS-MARKER-2"}
	issuer := useFakeTokenKeycloak(t, f)
	issuer.secrets[samlSecretKey(SamlExchangeClientManagement)] = "CS-MARKER-1"
	_, err := issuer.Issue(context.Background(), SamlExchangeClientManagement, "saml")
	require.NoError(t, err)
	assert.Equal(t, 1, f.secretReads)

	f.rejectTokens, f.secretReads = true, 0
	_, err = issuer.Issue(context.Background(), SamlExchangeClientManagement, "saml")
	require.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, kcCallStatus(err))
	assert.Equal(t, 1, f.secretReads, "다시 읽기는 한 번만 한다")
	assertNoSensitive(t, err.Error())
}

func TestSamlIssuer_ForgetKeepsNewerSecret(t *testing.T) {
	issuer := useFakeTokenKeycloak(t, &fakeTokenKeycloak{})
	key := samlSecretKey("c")
	issuer.secrets[key] = "new"
	issuer.forget("c", "old")
	assert.Equal(t, "new", issuer.secrets[key])
	issuer.forget("c", "new")
	assert.NotContains(t, issuer.secrets, key)
}

func TestSamlIssuer_FailuresLogOutWithoutLeaking(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kc      *fakeTokenKeycloak
		want    string
		logouts int
	}{
		{"교환 403", &fakeTokenKeycloak{exchangeStatus: 403}, "HTTP 403", 1},
		{"교환 500", &fakeTokenKeycloak{exchangeStatus: 500}, "HTTP 500", 1},
		{"교환 중 연결 끊김", &fakeTokenKeycloak{dropExchange: true}, "connection failed", 1},
		{"assertion 아님", &fakeTokenKeycloak{assertion: "x"}, "invalid response", 1},
		{"응답이 너무 김", &fakeTokenKeycloak{assertion: testAssertion + strings.Repeat("a", maxAwsSamlResponseLength)}, "over the AWS limit", 1},
		{"refresh token 없음", &fakeTokenKeycloak{noRefresh: true}, useRefreshTokenAttribute, 0},
		{"리다이렉트를 따라가지 않음", &fakeTokenKeycloak{redirect: true}, "HTTP 307", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			f := tc.kc
			issuer := useFakeTokenKeycloak(t, f)
			_, err := issuer.Issue(context.Background(), SamlExchangeClientManagement, "saml")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, tc.logouts, f.logouts)
			assertNoSensitive(t, err.Error()+logs.String())
			assert.NotContains(t, err.Error(), "127.0.0.1")
		})
	}
}

func TestSamlIssuer_LogoutFailureOnlyWarns(t *testing.T) {
	logs := captureLog(t)
	issuer := useFakeTokenKeycloak(t, &fakeTokenKeycloak{logoutStatus: 500})
	_, err := issuer.Issue(context.Background(), SamlExchangeClientManagement, "saml")
	require.NoError(t, err)
	assert.Contains(t, logs.String(), "[WARN]")
	assert.Contains(t, logs.String(), "logout")
	assertNoSensitive(t, logs.String())
}

func TestSamlIssuer_Concurrent(t *testing.T) {
	f := &fakeTokenKeycloak{}
	issuer := useFakeTokenKeycloak(t, f)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%3 == 0 {
				issuer.forget(SamlExchangeClientManagement, "CS-MARKER-1")
			}
			_, err := issuer.Issue(context.Background(), SamlExchangeClientManagement, "saml")
			assert.NoError(t, err)
		}(i)
	}
	wg.Wait()
	assert.Equal(t, 10, f.logouts)
}

// ---- assume ----

type fakeSamlIssuer struct {
	calls [][2]string
	err   error
}

func (f *fakeSamlIssuer) Issue(_ context.Context, exchange, saml string) (string, error) {
	f.calls = append(f.calls, [2]string{exchange, saml})
	return "ASSERTION", f.err
}

// noOidcKeycloak OIDC 로 대체하면 테스트를 실패시킨다
type noOidcKeycloak struct {
	mockKeycloakService
	t *testing.T
}

func (k *noOidcKeycloak) GetClientCredentialsToken(context.Context) (*gocloak.JWT, error) {
	k.t.Error("SAML 관리용 인증이 OIDC 토큰을 요청했다")
	return nil, errors.New("unexpected OIDC call")
}

func TestAssumeManagementRoleWithSaml(t *testing.T) {
	expires := time.Now().Add(47 * time.Minute).Truncate(time.Second)
	full := samlConfigValues(configKeyManagementSamlClient, "mgmt-saml", configKeyUserSamlClient, "user-saml")
	for _, tc := range []struct {
		name, role string
		values     map[string]string
		issueErr   error
		stsErr     error
		want       string // 비어 있으면 성공
		issued     bool
	}{
		{"성공", testMgmtRoleArn, full, nil, nil, "", true},
		{"관리용 클라이언트 없음(사용자용으로 대신하지 않음)", testMgmtRoleArn, samlConfigValues(configKeyUserSamlClient, "user-saml"), nil, nil, "missing " + configKeyManagementSamlClient, false},
		{"provider 없음", testMgmtRoleArn, map[string]string{"role_arn": testMgmtRoleArn, configKeyManagementSamlClient: "m"}, nil, nil, "missing saml_provider_arn", false},
		{"role_arn 이 공백", testMgmtRoleArn, map[string]string{"role_arn": " ", "saml_provider_arn": "p", configKeyManagementSamlClient: "m"}, nil, nil, "missing role_arn", false},
		{"다른 Role", testMgmtRoleArn + "x", full, nil, nil, "its own role_arn", false},
		{"DB 에 같은 값이 저장돼 있음", testMgmtRoleArn, samlConfigValues(configKeyManagementSamlClient, "x", configKeyUserSamlClient, "x"), nil, nil, "is the user SAML client", false},
		{"교환 실패", testMgmtRoleArn, full, errors.New("exchange failed"), nil, "exchange failed", true},
		{"STS 실패", testMgmtRoleArn, full, nil, errors.New("AccessDenied"), "AccessDenied", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, cfg := newSamlSetupService(t)
			cfg.Config = tc.values
			require.NoError(t, db.Save(cfg).Error)
			s := NewCspIdpConfigService(db, &noOidcKeycloak{t: t})
			issuer := &fakeSamlIssuer{err: tc.issueErr}
			var in *sts.AssumeRoleWithSAMLInput
			var region string
			s.samlIssuer = issuer
			s.samlSts = func(_ context.Context, r string, i *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error) {
				in, region = i, r
				return &sts.AssumeRoleWithSAMLOutput{Credentials: &ststypes.Credentials{AccessKeyId: aws.String("a"), SecretAccessKey: aws.String("b"),
					SessionToken: aws.String("c"), Expiration: &expires}}, tc.stsErr
			}
			cred, err := s.AssumeRoleWithIdpConfig(context.Background(), cfg.ID, tc.role, "session", 3600)
			assert.Equal(t, tc.issued, len(issuer.calls) == 1)
			if tc.want != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
				assert.NotContains(t, err.Error(), "ASSERTION")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, [2]string{SamlExchangeClientManagement, "mgmt-saml"}, issuer.calls[0])
			assert.Equal(t, int32(3600), aws.ToInt32(in.DurationSeconds))
			assert.Equal(t, testSamlProvider, aws.ToString(in.PrincipalArn))
			assert.Equal(t, testMgmtRoleArn, aws.ToString(in.RoleArn))
			assert.Equal(t, "ap-northeast-2", region)
			assert.Equal(t, expires, cred.ExpiresAt)
		})
	}
}

func TestSamlConnectionTestUses900Seconds(t *testing.T) {
	_, db, cfg := newSamlSetupService(t)
	s := NewCspIdpConfigService(db, &mockKeycloakService{})
	s.samlIssuer = &fakeSamlIssuer{}
	var duration int32
	s.samlSts = func(_ context.Context, _ string, i *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error) {
		duration = aws.ToInt32(i.DurationSeconds)
		return &sts.AssumeRoleWithSAMLOutput{Credentials: &ststypes.Credentials{AccessKeyId: aws.String("a"), SecretAccessKey: aws.String("b"),
			SessionToken: aws.String("c"), Expiration: aws.Time(time.Now())}}, nil
	}
	assert.ErrorContains(t, s.TestConnection(context.Background(), cfg.ID), configKeyManagementSamlClient)
	cfg.Config[configKeyManagementSamlClient] = "mgmt-saml"
	require.NoError(t, db.Save(cfg).Error)
	require.NoError(t, s.TestConnection(context.Background(), cfg.ID))
	assert.Equal(t, int32(900), duration)
}

func TestMgmtCredentialKeyDistinguishesSaml(t *testing.T) {
	mk := func(method model.AuthMethodType, kv ...string) string {
		return mgmtCredentialKey(&model.CspIdpConfig{ID: 1, AuthMethod: method, Config: samlConfigValues(kv...)})
	}
	keys := map[string]bool{
		mk(model.AuthMethodOIDC): true,
		mk(model.AuthMethodSAML, configKeyManagementSamlClient, "m1"):                           true,
		mk(model.AuthMethodSAML, configKeyManagementSamlClient, "m2"):                           true,
		mk(model.AuthMethodSAML, configKeyManagementSamlClient, "m1", "saml_provider_arn", "p"): true,
	}
	assert.Len(t, keys, 4)
	assert.Contains(t, mk(model.AuthMethodSAML), SamlExchangeClientManagement)
}

// ---- 클라이언트 분리 ----

func TestSamlClientSeparationOnSave(t *testing.T) {
	_, db, cfg := newSamlSetupService(t)
	s := NewCspIdpConfigService(db, &mockKeycloakService{})
	other := &model.CspIdpConfig{Name: "other", CspAccountID: cfg.CspAccountID, AuthMethod: model.AuthMethodSAML, IsActive: true,
		Config: samlConfigValues(configKeyManagementSamlClient, "other-mgmt", configKeyUserSamlClient, "other-user")}
	require.NoError(t, db.Create(other).Error)
	require.NoError(t, db.Create(&model.CspRole{Name: "r", CspType: "aws", ExtendedConfig: map[string]interface{}{configKeyUserSamlClient: "role-user"}}).Error)

	for _, tc := range []struct {
		name   string
		values map[string]string
		ok     bool
	}{
		{"새 키 없음", samlConfigValues(), true},
		{"빈 값은 없는 것과 같음", samlConfigValues(configKeyManagementSamlClient, " "), true},
		{"서로 다름", samlConfigValues(configKeyManagementSamlClient, "m", configKeyUserSamlClient, "u"), true},
		{"관리용만(기본 관리용 클라이언트)", samlConfigValues(configKeyManagementSamlClient, defaultManagementSamlClient), true},
		{"다른 Config 와 같은 관리용", samlConfigValues(configKeyManagementSamlClient, "other-mgmt"), true},
		{"대소문자만 다름", samlConfigValues(configKeyManagementSamlClient, "M", configKeyUserSamlClient, "m"), true},
		{"같은 값", samlConfigValues(configKeyManagementSamlClient, "x", configKeyUserSamlClient, "x"), false},
		{"사용자용 키를 빼고 기본 사용자용을 관리용으로", samlConfigValues(configKeyManagementSamlClient, awsSamlClientIDExample), false},
		{"사용자용에 기본 관리용", samlConfigValues(configKeyUserSamlClient, defaultManagementSamlClient), false},
		{"다른 Config 의 사용자용을 관리용으로", samlConfigValues(configKeyManagementSamlClient, "other-user"), false},
		{"다른 Config 의 관리용을 사용자용으로", samlConfigValues(configKeyUserSamlClient, "other-mgmt"), false},
		{"CspRole 의 사용자용을 관리용으로", samlConfigValues(configKeyManagementSamlClient, "role-user"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := s.cspIdpConfigRepo.GetByID(cfg.ID)
			require.NoError(t, err)
			_, err = s.UpdateCspIdpConfig(cfg.ID, &model.UpdateCspIdpConfigRequest{Config: tc.values})
			created, cerr := s.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "n-" + tc.name, CspAccountID: cfg.CspAccountID, AuthMethod: model.AuthMethodSAML, Config: tc.values})
			if tc.ok {
				require.NoError(t, err)
				require.NoError(t, cerr)
				assert.Nil(t, created.CspAccount, "생성 응답 형식은 기존과 같다")
				require.NoError(t, db.Delete(&model.CspIdpConfig{}, created.ID).Error)
				return
			}
			assert.True(t, IsIdpConfigRequestError(err), "%v", err)
			assert.True(t, IsIdpConfigRequestError(cerr), "%v", cerr)
			after, err := s.cspIdpConfigRepo.GetByID(cfg.ID)
			require.NoError(t, err)
			assert.Equal(t, before.Config, after.Config)
		})
	}
}

// readiness ④ 의 SAML 연결 테스트를 실제 교환 코드로 실행한다 (Keycloak HTTP 와 STS 는 가짜, 실제 AWS 호출 없음)
func TestSamlConnectionTest_ExchangeLogoutAndTimeout(t *testing.T) {
	ok := func(_ context.Context, _ string, _ *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error) {
		return &sts.AssumeRoleWithSAMLOutput{Credentials: &ststypes.Credentials{AccessKeyId: aws.String("AKIA-MARKER"), SecretAccessKey: aws.String("SK-MARKER"),
			SessionToken: aws.String("ST-MARKER"), Expiration: aws.Time(time.Now().Add(time.Hour))}}, nil
	}
	for _, tc := range []struct {
		name    string
		kc      *fakeTokenKeycloak
		stsErr  error
		timeout time.Duration
		want    string // 비어 있으면 성공
		sts     bool
	}{
		{name: "성공", kc: &fakeTokenKeycloak{}, timeout: 15 * time.Second, sts: true},
		{name: "교환 403", kc: &fakeTokenKeycloak{exchangeStatus: 403}, timeout: 15 * time.Second, want: "HTTP 403"},
		{name: "STS 거부", kc: &fakeTokenKeycloak{}, stsErr: errors.New("AccessDenied: not authorized"), timeout: 15 * time.Second, want: "AccessDenied", sts: true},
		{name: "교환 중 시간 제한이 지남", kc: &fakeTokenKeycloak{exchangeDelay: 400 * time.Millisecond}, timeout: 100 * time.Millisecond, want: "AWS SAML connection test failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			issuer := useFakeTokenKeycloak(t, tc.kc)
			_, db, cfg := newSamlSetupService(t)
			cfg.Config[configKeyManagementSamlClient] = "mgmt-saml"
			require.NoError(t, db.Save(cfg).Error)
			s := NewCspIdpConfigService(db, &noOidcKeycloak{t: t})
			s.samlIssuer = issuer
			stsCalls := 0
			s.samlSts = func(ctx context.Context, region string, in *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error) {
				stsCalls++
				out, _ := ok(ctx, region, in)
				return out, tc.stsErr
			}
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			err := s.TestConnection(ctx, cfg.ID)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
			}
			assert.Equal(t, tc.sts, stsCalls == 1)
			// 시간 제한이 지난 뒤에도 logout 은 보낸다 (교환 응답이 끝난 뒤 처리되므로 잠시 기다린다)
			require.Eventually(t, func() bool {
				tc.kc.mu.Lock()
				defer tc.kc.mu.Unlock()
				return tc.kc.logouts == 1
			}, 3*time.Second, 20*time.Millisecond, "교환 뒤에는 성공·실패와 관계없이 logout 한다")
			out := logs.String()
			if err != nil {
				out += err.Error()
			}
			assertNoSensitive(t, out)
			for _, v := range []string{"AKIA-MARKER", "SK-MARKER", "ST-MARKER", base64.RawURLEncoding.EncodeToString([]byte(testAssertion)), "saml:Assertion"} {
				assert.NotContains(t, out, v)
			}
		})
	}
}
