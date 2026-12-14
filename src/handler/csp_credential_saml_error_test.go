package handler

// IAM-BUG-064: 발급 핸들러의 상태 코드. 서비스·repository·CheckSAMLClientConfig 는 실제 코드이고
// Keycloak HTTP 서버와 DB(SQLite)만 테스트용이다. 실제 CSP 는 부르지 않는다

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const credTestClient = "urn:amazon:webservices"

// credKeycloak 사용자 조회와 SAML 클라이언트 조회 응답. exchanges 는 assertion 발급에 쓰는 토큰 요청 횟수
type credKeycloak struct {
	clients, mappers                        string
	clientsStatus, mappersStatus, checkAuth int
	dropClients                             bool
	state                                   *credKeycloakState
}

// credKeycloakState 서버 고루틴이 쓰고 테스트가 읽는 값.
// 연결을 끊는 응답에서는 HTTP 로 순서가 보장되지 않으므로 mutex 로 보호한다
type credKeycloakState struct {
	mu                 sync.Mutex
	lookups, exchanges int
	loggedIn           bool
}

func (k *credKeycloak) counts() (lookups, exchanges int) {
	k.state.mu.Lock()
	defer k.state.mu.Unlock()
	return k.state.lookups, k.state.exchanges
}

func (k *credKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, body string) {
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	k.state.mu.Lock()
	defer k.state.mu.Unlock()
	switch {
	case r.URL.Path == "/realms/master/protocol/openid-connect/token":
		// 첫 로그인(사용자 조회)은 성공하고, 그 뒤 클라이언트 확인용 로그인에만 checkAuth 를 쓴다
		if k.state.loggedIn {
			reply(k.checkAuth, `{"access_token":"fake","expires_in":60}`)
			return
		}
		k.state.loggedIn = true
		reply(0, `{"access_token":"fake","expires_in":600}`)
	case strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
		k.state.exchanges++
		reply(http.StatusServiceUnavailable, `{"error":"stop"}`) // assertion 단계에서 멈춰 STS 로 가지 않는다
	case strings.HasSuffix(r.URL.Path, "/users/kc-1"):
		reply(0, `{"id":"kc-1","username":"u","email":"u@example.invalid","firstName":"a","lastName":"b","enabled":true}`)
	case strings.HasSuffix(r.URL.Path, "/protocol-mappers/models"):
		reply(k.mappersStatus, k.mappers)
	case strings.HasSuffix(r.URL.Path, "/clients"):
		k.state.lookups++
		if k.dropClients {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		reply(k.clientsStatus, k.clients)
	default:
		reply(http.StatusTeapot, `{}`)
	}
}

type credFixture struct {
	h    *CspCredentialHandler
	db   *gorm.DB
	role *model.CspRole
}

func newCredFixture(t *testing.T, kc *credKeycloak, csp, samlClientID string) *credFixture {
	t.Helper()
	kc.state = &credKeycloakState{}
	// 실수로 외부를 부르지 않게 한다 (모든 실패는 STS 전에 일어나야 한다)
	t.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN", "admin")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD", "pw")
	t.Setenv("MC_IAM_MANAGER_PLATFORMADMIN_ID", "admin")
	t.Setenv("MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD", "pw")
	srv := httptest.NewServer(kc)
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: "cred-test", Host: srv.URL, Client: gocloak.NewClient(srv.URL), OIDCClientName: "oidc", OIDCClientSecret: "secret"}

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()))), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Workspace{}, &model.RoleMaster{}, &model.RoleSub{}, &model.UserWorkspaceRole{},
		&model.Organization{}, &model.UserOrganization{}, &model.GroupWorkspaceRole{},
		&model.CspAccount{}, &model.CspIdpConfig{}, &model.CspRole{}, &model.RoleMasterCspRoleMapping{}))

	user := &model.User{KcId: "kc-1", Username: "u"}
	require.NoError(t, db.Create(user).Error)
	ws := &model.Workspace{Name: "ws"}
	require.NoError(t, db.Create(ws).Error)
	master := &model.RoleMaster{Name: "r"}
	require.NoError(t, db.Create(master).Error)
	require.NoError(t, db.Create(&model.RoleSub{RoleID: master.ID, RoleType: constants.RoleTypeCSP}).Error)
	require.NoError(t, db.Create(&model.UserWorkspaceRole{UserID: user.ID, WorkspaceID: ws.ID, RoleID: master.ID}).Error)
	account := &model.CspAccount{Name: "a", CspType: csp}
	require.NoError(t, db.Create(account).Error)
	cfg := &model.CspIdpConfig{Name: "saml", CspAccountID: account.ID, AuthMethod: model.AuthMethodSAML, IsActive: true, Config: map[string]string{}}
	require.NoError(t, db.Create(cfg).Error)
	role := &model.CspRole{Name: "mciam-x", CspType: csp, Status: "created", CspAccountID: &account.ID, CspIdpConfigID: &cfg.ID,
		IdpIdentifier: "provider", IamIdentifier: "role"}
	if samlClientID != "" {
		role.ExtendedConfig = map[string]interface{}{"saml_client_id": samlClientID}
	}
	require.NoError(t, db.Create(role).Error)
	require.NoError(t, db.Create(&model.RoleMasterCspRoleMapping{RoleID: master.ID, CspRoleID: role.ID, AuthMethod: constants.AuthMethodSAML}).Error)
	return &credFixture{h: NewCspCredentialHandler(db), db: db, role: role}
}

func (f *credFixture) issue(t *testing.T, csp, region string) (int, map[string]string) {
	t.Helper()
	body := fmt.Sprintf(`{"workspaceId":"1","cspType":%q,"authMethod":"SAML","region":%q}`, csp, region)
	r := httptest.NewRequest(http.MethodPost, "/api/workspaces/temporary-credentials", strings.NewReader(body))
	r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(r, rec)
	c.Set("kcUserId", "kc-1")
	require.NoError(t, f.h.GetTemporaryCredentials(c))
	var out map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return rec.Code, out
}

func TestIssueCredentials_SAMLConfigErrors(t *testing.T) {
	const (
		found   = `[{"id":"c1","clientId":"` + credTestClient + `"}]`
		mapped  = `[{"name":"role","protocolMapper":"saml-role-list-mapper"}]`
		mapless = `[{"name":"x","protocolMapper":"saml-user-property-mapper"}]`
	)
	cases := []struct {
		name, clientID string
		kc             credKeycloak
		status         int
		msg            string
		lookups        int
	}{
		{"saml_client_id 없음", "", credKeycloak{}, 400, "saml_client_id 미등록", 0},
		{"클라이언트 없음", credTestClient, credKeycloak{clients: "[]"}, 400, "SAML 클라이언트 '" + credTestClient + "' 없음", 1},
		{"다른 클라이언트만 있음", "a&b", credKeycloak{clients: `[{"id":"c1","clientId":"a"}]`, mappers: mapped}, 400, "'a&b' 없음", 1},
		{"mapper 없음", credTestClient, credKeycloak{clients: found, mappers: mapless}, 400, "Role attribute mapper 없음", 1},
		{"문구가 403 판별 문자열과 겹침", "failed to assume AWS role", credKeycloak{clients: "[]"}, 400, "없음", 1},

		{"관리자 로그인 실패", credTestClient, credKeycloak{checkAuth: 401}, 500, "Keycloak admin 로그인 실패", 0},
		{"조회 401", credTestClient, credKeycloak{clientsStatus: 401, clients: "[]"}, 500, "HTTP 401", 1},
		{"조회 403", credTestClient, credKeycloak{clientsStatus: 403, clients: "[]"}, 500, "HTTP 403", 1},
		{"조회 500", credTestClient, credKeycloak{clientsStatus: 500, clients: "[]"}, 500, "HTTP 500", 1},
		{"연결 끊김", credTestClient, credKeycloak{dropClients: true}, 500, "조회 실패", 1},
		{"잘못된 JSON", credTestClient, credKeycloak{clients: "[{"}, 500, "파싱 실패", 1},
		{"null", credTestClient, credKeycloak{clients: "null"}, 500, "배열이 아님", 1},
		{"mapper null", credTestClient, credKeycloak{clients: found, mappers: "null"}, 500, "배열이 아님", 1},
	}
	for _, csp := range []string{"aws", "alibaba"} {
		for _, tc := range cases {
			t.Run(csp+"/"+tc.name, func(t *testing.T) {
				kc := tc.kc
				f := newCredFixture(t, &kc, csp, tc.clientID)
				status, body := f.issue(t, csp, "")
				assert.Equal(t, tc.status, status, "%v", body)
				assert.Contains(t, body["error"], tc.msg)
				if tc.status == http.StatusBadRequest {
					assert.Equal(t, "invalid_request", body["errorCode"])
					for _, secret := range []string{"fake", "secret", "http://", `"pw"`} {
						assert.NotContains(t, body["error"], secret)
					}
				} else {
					assert.Empty(t, body["errorCode"])
				}
				lookups, exchanges := kc.counts()
				assert.Zero(t, exchanges, "assertion 을 발급하지 않는다")
				if tc.lookups > 0 {
					assert.GreaterOrEqual(t, lookups, 1)
				} else {
					assert.Zero(t, lookups)
				}
			})
		}
		// 정상 설정이면 확인을 통과해 assertion 발급으로 넘어간다 (가짜 Keycloak 이 거기서 멈춘다)
		t.Run(csp+"/정상 설정", func(t *testing.T) {
			kc := &credKeycloak{clients: found, mappers: mapped}
			f := newCredFixture(t, kc, csp, credTestClient)
			status, body := f.issue(t, csp, "")
			assert.Equal(t, http.StatusInternalServerError, status)
			assert.Contains(t, body["error"], "SAML Assertion 발급 실패")
			_, exchanges := kc.counts()
			assert.Positive(t, exchanges)
		})
	}
}

// 기존 오류 분기는 바뀌지 않는다
func TestIssueCredentials_ExistingErrorsUnchanged(t *testing.T) {
	newFixture := func(t *testing.T) *credFixture { return newCredFixture(t, &credKeycloak{}, "aws", credTestClient) }
	t.Run("region 형식 오류 400", func(t *testing.T) {
		status, body := newFixture(t).issue(t, "aws", "Seoul")
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_region", body["errorCode"])
	})
	t.Run("매핑 없음 403", func(t *testing.T) {
		status, body := newFixture(t).issue(t, "gcp", "")
		assert.Equal(t, http.StatusForbidden, status)
		assert.Contains(t, body["error"], "No suitable CSP role mapping found")
		assert.Empty(t, body["errorCode"])
	})
	t.Run("워크스페이스 역할 없음 403", func(t *testing.T) {
		f := newFixture(t)
		require.NoError(t, f.db.Where("1 = 1").Delete(&model.UserWorkspaceRole{}).Error)
		status, _ := f.issue(t, "aws", "")
		assert.Equal(t, http.StatusForbidden, status)
	})
	t.Run("매핑 대상이 2개 409", func(t *testing.T) {
		f := newFixture(t)
		other := *f.role
		other.ID, other.Name = 0, "mciam-y"
		require.NoError(t, f.db.Create(&other).Error)
		require.NoError(t, f.db.Create(&model.RoleMasterCspRoleMapping{RoleID: 1, CspRoleID: other.ID, AuthMethod: constants.AuthMethodSAML}).Error)
		status, _ := f.issue(t, "aws", "")
		assert.Equal(t, http.StatusConflict, status)
	})
}
