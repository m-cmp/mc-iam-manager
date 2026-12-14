package service

// IAM-BUG-064: SAML 설정이 없는 것을 확인했을 때만 ErrSAMLConfigMissing 이다.
// CheckSAMLClientConfig 는 실제 코드이고 Keycloak HTTP 서버만 가짜다

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	roleMapperJSON  = `[{"id":"m1","name":"aws-role","protocolMapper":"saml-role-list-mapper"}]`
	otherMapperJSON = `[{"id":"m2","name":"x","protocolMapper":"saml-user-property-mapper"}]`
)

// fakeSamlKeycloak 클라이언트·mapper 조회 응답을 정하고, 받은 요청을 기록한다
type fakeSamlKeycloak struct {
	loginStatus, clientsStatus, mappersStatus int // 0 이면 200
	clients                                   string
	mappers                                   map[string]string // Keycloak 클라이언트 id → 응답
	drop                                      string            // clients·mappers 조회에서 연결을 끊는다
	seen                                      *samlKeycloakRequests
}

// samlKeycloakRequests 서버 고루틴이 쓰고 테스트가 읽는 요청 기록.
// 연결을 끊는 응답에서는 HTTP 로 순서가 보장되지 않으므로 mutex 로 보호한다
type samlKeycloakRequests struct {
	mu      sync.Mutex
	queries []url.Values
	mappers []string
}

func (f *fakeSamlKeycloak) queries() []url.Values {
	f.seen.mu.Lock()
	defer f.seen.mu.Unlock()
	return append([]url.Values(nil), f.seen.queries...)
}

func (f *fakeSamlKeycloak) mapperIDs() []string {
	f.seen.mu.Lock()
	defer f.seen.mu.Unlock()
	return append([]string(nil), f.seen.mappers...)
}

func (f *fakeSamlKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	dropConn := func() {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}
	const clients = "/admin/realms/saml-test/clients"
	switch {
	case strings.HasSuffix(r.URL.Path, "/openid-connect/token"):
		reply(f.loginStatus, `{"access_token":"fake","expires_in":60}`)
	case r.URL.Path == clients:
		f.seen.mu.Lock()
		f.seen.queries = append(f.seen.queries, r.URL.Query())
		f.seen.mu.Unlock()
		if f.drop == "clients" {
			dropConn()
			return
		}
		reply(f.clientsStatus, f.clients)
	case strings.HasPrefix(r.URL.Path, clients+"/") && strings.HasSuffix(r.URL.Path, "/protocol-mappers/models"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, clients+"/"), "/protocol-mappers/models")
		f.seen.mu.Lock()
		f.seen.mappers = append(f.seen.mappers, id)
		f.seen.mu.Unlock()
		if f.drop == "mappers" {
			dropConn()
			return
		}
		reply(f.mappersStatus, f.mappers[id])
	default:
		reply(http.StatusTeapot, `{}`)
	}
}

func useFakeSamlKeycloak(t *testing.T, f *fakeSamlKeycloak) {
	t.Helper()
	f.seen = &samlKeycloakRequests{}
	srv := httptest.NewServer(f)
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: "saml-test", Host: srv.URL, Client: gocloak.NewClient(srv.URL)}
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN", "admin")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD", "pw")
}

func clientJSON(id, clientID string) string {
	return fmt.Sprintf(`{"id":%q,"clientId":%q,"protocol":"saml"}`, id, clientID)
}

const samlTestClient = "urn:amazon:webservices"

// samlCheckCases missing 이 true 이면 ErrSAMLConfigMissing(400), false 이고 ok 도 false 이면 일반 오류(500)
var samlCheckCases = []struct {
	name        string
	kc          fakeSamlKeycloak
	missing, ok bool
}{
	{"정상", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": roleMapperJSON}}, false, true},
	{"일치하는 클라이언트가 두 번째", fakeSamlKeycloak{clients: "[" + clientJSON("c0", "other") + "," + clientJSON("c1", samlTestClient) + "]",
		mappers: map[string]string{"c0": otherMapperJSON, "c1": roleMapperJSON}}, false, true},

	{"클라이언트 0개", fakeSamlKeycloak{clients: "[]"}, true, false},
	{"다른 클라이언트만 있음", fakeSamlKeycloak{clients: "[" + clientJSON("c0", "other") + "]", mappers: map[string]string{"c0": roleMapperJSON}}, true, false},
	{"대소문자만 다름", fakeSamlKeycloak{clients: "[" + clientJSON("c0", "URN:amazon:webservices") + "]", mappers: map[string]string{"c0": roleMapperJSON}}, true, false},
	{"mapper 0개", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": "[]"}}, true, false},
	{"다른 mapper 만 있음", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": otherMapperJSON}}, true, false},
	{"두 번째가 일치하고 그 클라이언트에 mapper 없음", fakeSamlKeycloak{clients: "[" + clientJSON("c0", "other") + "," + clientJSON("c1", samlTestClient) + "]",
		mappers: map[string]string{"c0": roleMapperJSON, "c1": "[]"}}, true, false},

	{"로그인 401", fakeSamlKeycloak{loginStatus: 401}, false, false},
	{"로그인 500", fakeSamlKeycloak{loginStatus: 500}, false, false},
	{"클라이언트 조회 401", fakeSamlKeycloak{clientsStatus: 401, clients: "[]"}, false, false},
	{"클라이언트 조회 403", fakeSamlKeycloak{clientsStatus: 403, clients: "[]"}, false, false},
	{"클라이언트 조회 404", fakeSamlKeycloak{clientsStatus: 404, clients: "[]"}, false, false},
	{"클라이언트 조회 500", fakeSamlKeycloak{clientsStatus: 500, clients: "[]"}, false, false},
	{"클라이언트 조회 중 연결 끊김", fakeSamlKeycloak{drop: "clients"}, false, false},
	{"클라이언트 응답이 잘못된 JSON", fakeSamlKeycloak{clients: "[{"}, false, false},
	{"클라이언트 응답이 빈 본문", fakeSamlKeycloak{clients: ""}, false, false},
	{"클라이언트 응답이 null", fakeSamlKeycloak{clients: "null"}, false, false},
	{"클라이언트 응답이 객체", fakeSamlKeycloak{clients: `{"error":"x"}`}, false, false},
	{"클라이언트 항목이 null", fakeSamlKeycloak{clients: "[null]"}, false, false},
	{"클라이언트 항목에 clientId 없음", fakeSamlKeycloak{clients: `[{"id":"c1"}]`}, false, false},
	{"일치하는 클라이언트에 id 없음", fakeSamlKeycloak{clients: fmt.Sprintf(`[{"clientId":%q}]`, samlTestClient)}, false, false},
	{"mapper 조회 403", fakeSamlKeycloak{mappersStatus: 403, clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": "[]"}}, false, false},
	{"mapper 조회 500", fakeSamlKeycloak{mappersStatus: 500, clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": "[]"}}, false, false},
	{"mapper 조회 중 연결 끊김", fakeSamlKeycloak{drop: "mappers", clients: "[" + clientJSON("c1", samlTestClient) + "]"}, false, false},
	{"mapper 응답이 잘못된 JSON", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": "[{"}}, false, false},
	{"mapper 응답이 null", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": "null"}}, false, false},
	{"mapper 응답이 객체", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": `{}`}}, false, false},
	{"mapper 항목에 protocolMapper 없음", fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": `[{"name":"x"}]`}}, false, false},
}

func TestCheckSAMLClientConfig_MissingOrFailed(t *testing.T) {
	for _, tc := range samlCheckCases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.kc
			useFakeSamlKeycloak(t, &f)
			_, err := NewKeycloakService().CheckSAMLClientConfig(context.Background(), samlTestClient)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			assert.Equal(t, tc.missing, isSAMLConfigMissing(err), "%v", err)
			for _, id := range f.mapperIDs() {
				assert.Equal(t, "c1", id, "일치하는 클라이언트의 mapper 만 조회한다")
			}
		})
	}
}

// clientId 는 저장된 값 그대로 하나의 파라미터로 전달된다
func TestCheckSAMLClientConfig_SendsExactClientID(t *testing.T) {
	for _, id := range []string{"urn:amazon:webservices", "https://signin.aws.amazon.com/saml", "a+b", "a&b", "a&search=true", "a#b", "a%2Bb", "a%zz", "a b", " a ",
		"https://x.example/saml?id=1&k=2", "한글"} {
		t.Run(id, func(t *testing.T) {
			f := fakeSamlKeycloak{clients: "[" + clientJSON("c1", id) + "]", mappers: map[string]string{"c1": roleMapperJSON}}
			useFakeSamlKeycloak(t, &f)
			_, err := NewKeycloakService().CheckSAMLClientConfig(context.Background(), id)
			require.NoError(t, err)
			require.Len(t, f.queries(), 1)
			assert.Equal(t, url.Values{"clientId": {id}}, f.queries()[0])
		})
	}
}

// 'a' 만 있을 때 'a&b' 는 없음이고 a 의 mapper 를 보지 않는다
func TestCheckSAMLClientConfig_DoesNotUseOtherClient(t *testing.T) {
	f := fakeSamlKeycloak{clients: "[" + clientJSON("c0", "a") + "]", mappers: map[string]string{"c0": roleMapperJSON}}
	useFakeSamlKeycloak(t, &f)
	_, err := NewKeycloakService().CheckSAMLClientConfig(context.Background(), "a&b")
	assert.True(t, isSAMLConfigMissing(err), "%v", err)
	assert.Empty(t, f.mapperIDs())
}

// 실제 CheckSAMLClientConfig 를 쓰고 assertion 발급 횟수를 센다
type samlCheckKC struct {
	KeycloakService
	assertions int
}

func (k *samlCheckKC) GetSamlAssertionByServiceAccount(context.Context, string) (string, error) {
	k.assertions++
	return "assertion", nil
}

type countingAlibaba struct {
	mockAlibabaCredService
	samlCalls int
}

func (c *countingAlibaba) AssumeRoleWithSAML(ctx context.Context, provider, role, assertion, region string) (*model.CspCredentialResponse, error) {
	c.samlCalls++
	return c.mockAlibabaCredService.AssumeRoleWithSAML(ctx, provider, role, assertion, region)
}

// 발급: 설정이 없거나 확인하지 못하면 assertion·STS 를 부르지 않고, 정상이면 기존 흐름대로 한 번씩 부른다
func TestGetTemporaryCredentials_SAMLConfigErrors(t *testing.T) {
	for _, csp := range []string{"aws", "alibaba"} {
		run := func(t *testing.T, f *fakeSamlKeycloak, ext map[string]interface{}) (err error, calls int) {
			useFakeSamlKeycloak(t, f)
			kc := &samlCheckKC{KeycloakService: NewKeycloakService()}
			aws, ali := &mockAwsCredService{samlResult: awsSamlCred}, &countingAlibaba{mockAlibabaCredService: mockAlibabaCredService{result: alibabaSamlCred}}
			mapping := buildMapping(constants.AuthMethodSAML, idpArn, roleArn, model.AuthMethodSAML, nil)
			mapping.CspRoles[0].ExtendedConfig = ext
			svc := newCredServiceWithMocks(credServiceDeps{aws: aws, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, kc: kc,
				userRepo: &mockUserRepoForCred{role: stdUserRole()}, mapRepo: &mockCspMappingRepo{mapping: mapping}})
			svc.alibabaCredService = ali
			_, err = svc.GetTemporaryCredentials(context.Background(), 1, "kc_user_id", req(csp, "SAML"))
			sts := aws.samlCalls + ali.samlCalls
			assert.Equal(t, kc.assertions, sts, "assertion 과 STS 호출 횟수가 같다")
			return err, sts
		}
		for name, ext := range map[string]map[string]interface{}{"설정 없음": nil, "빈 값": {"saml_client_id": ""}} {
			t.Run(csp+"/saml_client_id "+name, func(t *testing.T) {
				f := &fakeSamlKeycloak{}
				err, calls := run(t, f, ext)
				assert.True(t, isSAMLConfigMissing(err), "%v", err)
				assert.ErrorContains(t, err, "PUT /api/roles/csp/id/")
				assert.Zero(t, calls)
				assert.Empty(t, f.queries(), "Keycloak 을 조회하지 않는다")
			})
		}
		for _, tc := range samlCheckCases {
			t.Run(csp+"/"+tc.name, func(t *testing.T) {
				f := tc.kc
				err, calls := run(t, &f, map[string]interface{}{"saml_client_id": samlTestClient})
				if tc.ok {
					require.NoError(t, err)
					assert.Equal(t, 1, calls)
					return
				}
				require.Error(t, err)
				assert.Equal(t, tc.missing, isSAMLConfigMissing(err), "%v", err)
				assert.Zero(t, calls)
			})
		}
	}
}

// 진단 API 의 3단계: 단계별 결과 형식은 그대로이고 같은 확인을 쓴다
func TestValidateAWSWithSAML_Step3_UsesSameClientCheck(t *testing.T) {
	for _, tc := range []struct {
		name, existing string
		wantStep3OK    bool
	}{{"특수문자가 있는 클라이언트를 찾음", "a+b&c", true}, {"다른 클라이언트만 있음", "a", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeSamlKeycloak{clients: "[" + clientJSON("c1", tc.existing) + "]", mappers: map[string]string{"c1": roleMapperJSON}}
			useFakeSamlKeycloak(t, &f)
			mapping := buildValMapping("SAML", "arn:aws:iam::123:saml-provider/keycloak", "arn:aws:iam::123:role/test-role")
			mapping.CspRoles[0].ExtendedConfig = map[string]interface{}{"saml_client_id": "a+b&c"}
			svc := newValService(stdValUserRole(), nil, mapping, nil, &mockValKcService{samlAssertion: "x"}, &mockValAwsService{samlResult: awsSamlCred})
			svc.keycloakService = &samlCheckKC{KeycloakService: NewKeycloakService()}

			resp, err := svc.ValidateCredentials(context.Background(), 1, "kc_user", valReq("aws", "SAML"))
			require.NoError(t, err)
			require.Greater(t, len(resp.Steps), 2)
			if tc.wantStep3OK {
				assert.NotEqual(t, 3, resp.FailedStep)
				assert.Equal(t, "ok", string(resp.Steps[2].Status))
			} else {
				assert.False(t, resp.Valid)
				assert.Equal(t, 3, resp.FailedStep)
			}
		})
	}
}

// CspRole 생성 시 확인이 실패하면 지금처럼 오류를 돌려준다 (CreateCspRole 은 경고만 남긴다)
func TestEnsureKeycloakClientForCspRole_SpecialCharacters(t *testing.T) {
	f := fakeSamlKeycloak{clients: "[" + clientJSON("c1", "a+b&c") + "]", mappers: map[string]string{"c1": roleMapperJSON}}
	useFakeSamlKeycloak(t, &f)
	s := &CspRoleService{keycloakService: NewKeycloakService()}
	check := func(id string) error {
		return s.ensureKeycloakClientForCspRole(&model.CreateCspRoleRequest{CspType: "aws", AuthMethod: constants.AuthMethodSAML,
			ExtendedConfig: map[string]interface{}{"saml_client_id": id}}, &model.CspRole{ID: 1})
	}
	require.NoError(t, check("a+b&c"))
	assert.ErrorContains(t, check("a"), "SAML client check failed")
}

func isSAMLConfigMissing(err error) bool { return errors.Is(err, ErrSAMLConfigMissing) }
