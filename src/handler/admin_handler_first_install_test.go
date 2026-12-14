package handler

// IAM-BUG-068: realm 이 없는 첫 설치. Keycloak HTTP 서버만 가짜이고,
// HasPlatformAdminUser 와 SetupInitialKeycloakAdmin 은 실제 코드를 이어서 실행한다

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const installTestRealm = "install-test"

// fakeKeycloak 상태를 가진 가짜 Keycloak. 토큰 발급과 조회(GET)를 뺀 요청은 모두 쓰기로 기록한다
type fakeKeycloak struct {
	mu          sync.Mutex
	realm       bool
	user, role  bool // 설치 사용자와 platformAdmin realm 역할
	assigned    bool // 사용자에게 platformAdmin 이 부여됨
	clients     map[string]bool
	realmStatus int    // 0 이 아니면 realm 조회가 이 상태로 실패한다
	realmBody   string // realmStatus 와 함께 돌려줄 본문 (비면 {"error":"x"})
	dropRealm   bool   // realm 조회 중 연결을 끊는다
	slowRealm   time.Duration
	roleStatus  int    // 0 이 아니면 platformAdmin 역할 조회가 이 상태로 실패한다
	roleBody    string // roleStatus 와 함께 돌려줄 errorMessage
	dropRole    bool   // platformAdmin 역할 조회 중 연결을 끊는다
	writes      []string
	tokens      int
}

func (f *fakeKeycloak) count(write string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, w := range f.writes {
		if w == write {
			n++
		}
	}
	return n
}

func (f *fakeKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, body interface{}) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	if r.URL.Path == "/realms/master/protocol/openid-connect/token" {
		f.tokens++
		reply(http.StatusOK, map[string]interface{}{"access_token": "fake", "expires_in": 60})
		return
	}
	base := "/admin/realms/" + installTestRealm
	createRealm := r.Method == http.MethodPost && strings.TrimSuffix(r.URL.Path, "/") == "/admin/realms"
	path := strings.TrimPrefix(r.URL.Path, base)
	if r.Method != http.MethodGet {
		name := path
		if createRealm {
			name = "/realm"
		}
		f.writes = append(f.writes, r.Method+" "+name)
	}
	created := func(id string) {
		w.Header().Set("Location", "http://"+r.Host+base+"/x/"+id)
		w.WriteHeader(http.StatusCreated)
	}
	notFound := func() { reply(http.StatusNotFound, map[string]string{"error": "not found"}) }

	switch {
	case createRealm:
		if f.realm {
			reply(http.StatusConflict, map[string]string{"errorMessage": "Conflict detected"})
			return
		}
		f.realm = true
		created(installTestRealm)
	case r.Method == http.MethodGet && r.URL.Path == base:
		time.Sleep(f.slowRealm)
		switch {
		case f.dropRealm:
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case f.realmStatus != 0 && f.realmBody != "":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(f.realmStatus)
			_, _ = w.Write([]byte(f.realmBody))
		case f.realmStatus != 0:
			reply(f.realmStatus, map[string]string{"error": "x"})
		case !f.realm:
			reply(http.StatusNotFound, map[string]string{"error": "Realm not found."})
		default:
			reply(http.StatusOK, map[string]interface{}{"realm": installTestRealm, "accessTokenLifespan": 60})
		}
	case !f.realm:
		notFound()
	case r.Method == http.MethodPut && r.URL.Path == base:
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && path == "/clients":
		out := []map[string]interface{}{}
		if id := r.URL.Query().Get("clientId"); f.clients[id] {
			out = append(out, map[string]interface{}{"id": id, "clientId": id, "serviceAccountsEnabled": true})
		}
		reply(http.StatusOK, out)
	case r.Method == http.MethodPost && path == "/clients":
		var c struct {
			ClientID string `json:"clientId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.clients[c.ClientID] = true
		created(c.ClientID)
	case strings.HasPrefix(path, "/clients/"):
		if r.Method == http.MethodGet {
			reply(http.StatusOK, map[string]string{"value": "secret"})
			return
		}
		created("m1")
	case r.Method == http.MethodGet && path == "/users":
		out := []map[string]string{}
		if f.user {
			out = append(out, map[string]string{"id": "u1", "username": "installer"})
		}
		reply(http.StatusOK, out)
	case r.Method == http.MethodPost && path == "/users":
		f.user = true
		created("u1")
	case r.Method == http.MethodPut && path == "/users/u1/reset-password":
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && path == "/roles/platformAdmin":
		if f.dropRole {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		if f.roleStatus != 0 {
			reply(f.roleStatus, map[string]string{"errorMessage": f.roleBody})
			return
		}
		if !f.role {
			notFound()
			return
		}
		reply(http.StatusOK, map[string]string{"id": "r1", "name": "platformAdmin"})
	case r.Method == http.MethodPost && path == "/roles":
		f.role = true
		created("platformAdmin")
	case r.Method == http.MethodGet && path == "/roles/platformAdmin/users":
		out := []map[string]string{}
		if f.assigned {
			out = append(out, map[string]string{"id": "u1"})
		}
		reply(http.StatusOK, out)
	case r.Method == http.MethodPost && path == "/users/u1/role-mappings/realm":
		f.assigned = true
		w.WriteHeader(http.StatusNoContent)
	default:
		reply(http.StatusTeapot, map[string]string{"error": r.Method + " " + r.URL.Path})
	}
}

func useFakeKeycloak(t *testing.T, f *fakeKeycloak) {
	t.Helper()
	if f.clients == nil {
		f.clients = map[string]bool{}
	}
	useFakeKeycloakServer(t, httptest.NewServer(f), "")
}

// useFakeKeycloakServer srv 를 Keycloak 으로 쓴다. prefix 는 Keycloak 주소 뒤에 붙는 경로다
func useFakeKeycloakServer(t *testing.T, srv *httptest.Server, prefix string) {
	t.Helper()
	host := srv.URL + prefix
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: installTestRealm, Host: host, Client: gocloak.NewClient(host),
		ClientName: "web", ClientSecret: "secret", OIDCClientName: "oidc", OIDCClientID: "oidc", OIDCClientSecret: "secret"}
	for k, v := range map[string]string{
		"MC_IAM_MANAGER_KEYCLOAK_ADMIN": "admin", "MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD": "pw",
		"MC_IAM_MANAGER_PLATFORMADMIN_ID": "installer", "MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD": "pw",
		"MC_IAM_MANAGER_PLATFORMADMIN_FIRSTNAME": "a", "MC_IAM_MANAGER_PLATFORMADMIN_LASTNAME": "b",
		"MC_IAM_MANAGER_PLATFORMADMIN_EMAIL": "installer@example.invalid",
	} {
		t.Setenv(k, v)
	}
}

// install SetupInitialAdmin 핸들러와 같은 순서: 관리자 로그인 → 설치 여부 확인 → Keycloak 설치
func install(t *testing.T) (blocked bool, resp initialAdminBlock, userID string, err error) {
	t.Helper()
	ctx, kc := context.Background(), service.NewKeycloakService()
	token, loginErr := kc.KeycloakAdminLogin(ctx)
	require.NoError(t, loginErr)
	if blocked, resp = initialAdminAlreadyDone(ctx, kc, token.AccessToken); blocked {
		return blocked, resp, "", nil
	}
	userID, err = kc.SetupInitialKeycloakAdmin(ctx, token)
	return false, resp, userID, err
}

// callInitialAdmin 실제 핸들러를 부른다. Keycloak 단계에서 끝나는 경우에만 쓴다 (그 뒤의 DB 서비스는 비어 있다)
func callInitialAdmin(t *testing.T) (int, model.Response) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/initial-admin", strings.NewReader(`{"email":"a@example.invalid"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	h := &AdminHandler{keycloakService: service.NewKeycloakService()}
	require.NoError(t, h.SetupInitialAdmin(echo.New().NewContext(req, rec)))
	var body model.Response
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return rec.Code, body
}

// 실제 코드의 대기 시간(5초 2회) 때문에 10초쯤 걸린다
func TestFirstInstall_CreatesMissingRealmOnce(t *testing.T) {
	f := &fakeKeycloak{}
	useFakeKeycloak(t, f)

	blocked, resp, userID, err := install(t)
	require.False(t, blocked, "%+v", resp)
	require.NoError(t, err)
	assert.Equal(t, "u1", userID)
	assert.Equal(t, 1, f.count("POST /realm"), "realm 을 한 번 만든다")
	assert.Equal(t, 2, f.count("POST /clients"), "로그인용과 OIDC 클라이언트")
	assert.Equal(t, 1, f.count("PUT /users/u1/reset-password"))
	assert.Equal(t, 0, f.count("PUT "), "새 realm 은 만들 때 토큰 유효 시간을 정하므로 따로 바꾸지 않는다")
	assert.True(t, f.assigned)

	// 설치가 끝난 뒤 다시 부르면 403 이고 아무것도 쓰지 않는다
	before := len(f.writes)
	code, body := callInitialAdmin(t)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "platform admin is already initialized", body.Message)
	assert.Len(t, f.writes, before)
}

func TestFirstInstall_ExistingRealmWithoutAdmin(t *testing.T) {
	// 사용자와 역할은 있지만 아직 부여되지 않은 상태 (대기 없이 진행된다)
	f := &fakeKeycloak{realm: true, user: true, role: true}
	useFakeKeycloak(t, f)

	blocked, resp, userID, err := install(t)
	require.False(t, blocked, "%+v", resp)
	require.NoError(t, err)
	assert.Equal(t, "u1", userID)
	assert.Equal(t, 0, f.count("POST /realm"), "있는 realm 은 다시 만들지 않는다")
	assert.Equal(t, 1, f.count("PUT "), "기존 realm 의 토큰 유효 시간을 맞춘다 (기존 동작)")
	assert.Equal(t, 0, f.count("PUT /users/u1/reset-password"), "기존 사용자의 비밀번호는 바꾸지 않는다")
	assert.True(t, f.assigned)
}

func TestInitialAdmin_AlreadyInstalledWritesNothing(t *testing.T) {
	f := &fakeKeycloak{realm: true, user: true, role: true, assigned: true}
	useFakeKeycloak(t, f)
	code, body := callInitialAdmin(t)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, model.Response{Error: true, Message: "platform admin is already initialized"}, body)
	assert.Empty(t, f.writes)
}

// realm 조회가 404 가 아닌 이유로 실패하면 설치 전으로 보지 않는다 (인증 없는 API 이므로 막는 쪽으로 처리한다)
var realmLookupFailures = map[string]func(f *fakeKeycloak){
	"401": func(f *fakeKeycloak) { f.realmStatus = http.StatusUnauthorized },
	"403": func(f *fakeKeycloak) { f.realmStatus = http.StatusForbidden },
	"500": func(f *fakeKeycloak) { f.realmStatus = http.StatusInternalServerError },
	"502": func(f *fakeKeycloak) { f.realmStatus = http.StatusBadGateway },
	"500, 본문에 404 문자열": func(f *fakeKeycloak) {
		f.realmStatus, f.realmBody = http.StatusInternalServerError, "404 Not Found"
	},
	"연결 끊김": func(f *fakeKeycloak) { f.dropRealm = true },
}

func TestInitialAdmin_RealmLookupFailureWritesNothing(t *testing.T) {
	for name, fail := range realmLookupFailures {
		for _, installed := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/설치 전", true: "/설치 후"}[installed], func(t *testing.T) {
				f := &fakeKeycloak{realm: installed, user: installed, role: installed, assigned: installed}
				fail(f)
				useFakeKeycloak(t, f)
				code, body := callInitialAdmin(t)
				assert.Equal(t, http.StatusInternalServerError, code)
				assert.Equal(t, "Failed to check existing platform admin", body.Message)
				assert.Empty(t, f.writes)
			})
		}
	}
}

// 확인을 거치지 않고 바로 불러도 404 가 아닌 오류에서는 realm 을 만들지 않는다
func TestSetupInitialKeycloakAdmin_RealmLookupFailureWritesNothing(t *testing.T) {
	for name, fail := range realmLookupFailures {
		t.Run(name, func(t *testing.T) {
			f := &fakeKeycloak{}
			fail(f)
			useFakeKeycloak(t, f)
			_, err := service.NewKeycloakService().SetupInitialKeycloakAdmin(context.Background(), &gocloak.JWT{AccessToken: "fake"})
			require.Error(t, err)
			assert.Empty(t, f.writes)
		})
	}
}

func TestInitialAdmin_KeycloakUnreachable(t *testing.T) {
	f := &fakeKeycloak{}
	useFakeKeycloak(t, f)
	config.KC.Client = gocloak.NewClient("http://127.0.0.1:1")
	code, _ := callInitialAdmin(t)
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.Zero(t, f.tokens)
	assert.Empty(t, f.writes)
}

// realm 이 있는데 프록시 등이 조회에만 404 를 돌려줘도, realm 생성이 409 로 거절되면 거기서 끝난다.
// 클라이언트·사용자·역할·비밀번호는 바꾸지 않는다
func TestInitialAdmin_MisleadingRealm404StopsAtConflict(t *testing.T) {
	for name, body := range map[string]string{"JSON 404": "", "프록시 HTML 404": "<html>404</html>"} {
		t.Run(name, func(t *testing.T) {
			f := &fakeKeycloak{realm: true, user: true, role: true, assigned: true, realmStatus: http.StatusNotFound, realmBody: body}
			useFakeKeycloak(t, f)
			code, resp := callInitialAdmin(t)
			assert.Equal(t, http.StatusInternalServerError, code)
			assert.True(t, resp.Error)
			// 설치 여부 확인에서 막히거나(수정 전), realm 생성만 시도하고 409 로 끝난다
			for _, w := range f.writes {
				assert.Equal(t, "POST /realm", w, "realm 생성 시도 말고는 쓰지 않는다")
			}
			assert.LessOrEqual(t, len(f.writes), 1)
		})
	}
}

// 시간 초과도 "없음"이 아니라 조회 실패다
func TestFirstInstall_RealmLookupTimeoutWritesNothing(t *testing.T) {
	f := &fakeKeycloak{slowRealm: 300 * time.Millisecond}
	useFakeKeycloak(t, f)
	kc := service.NewKeycloakService()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	blocked, resp := initialAdminAlreadyDone(ctx, kc, "fake")
	assert.True(t, blocked)
	assert.Equal(t, http.StatusInternalServerError, resp.status)

	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	_, err := kc.SetupInitialKeycloakAdmin(ctx2, &gocloak.JWT{AccessToken: "fake"})
	require.Error(t, err)
	assert.ErrorIs(t, ctx2.Err(), context.DeadlineExceeded)
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Empty(t, f.writes)
}

// platformAdmin 역할 조회가 HTTP 404 일 때만 "역할 없음"이다. 주소·포트·본문에 "404" 가 있어도 다른 오류는 500 이고, 아무것도 쓰지 않는다
func TestInitialAdmin_RoleLookupFailureWritesNothing(t *testing.T) {
	listen404 := func(t *testing.T) net.Listener {
		for port := 40400; port < 40500; port++ {
			if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
				return l
			}
		}
		t.Skip("포트 번호에 404 가 든 빈 포트가 없다")
		return nil
	}
	cases := []struct {
		name   string
		kc     func(*fakeKeycloak)
		prefix string
		port   bool
	}{
		{name: "401", kc: func(f *fakeKeycloak) { f.roleStatus = http.StatusUnauthorized }},
		{name: "403", kc: func(f *fakeKeycloak) { f.roleStatus = http.StatusForbidden }},
		{name: "500", kc: func(f *fakeKeycloak) { f.roleStatus = http.StatusInternalServerError }},
		{name: "연결 끊김", kc: func(f *fakeKeycloak) { f.dropRole = true }},
		{name: "500, 본문에 404", kc: func(f *fakeKeycloak) { f.roleStatus, f.roleBody = http.StatusInternalServerError, "upstream 404" }},
		{name: "403, 본문에 404", kc: func(f *fakeKeycloak) { f.roleStatus, f.roleBody = http.StatusForbidden, "upstream 404" }},
		{name: "연결 끊김, 주소에 404", kc: func(f *fakeKeycloak) { f.dropRole = true }, prefix: "/kc404"},
		{name: "연결 끊김, 포트에 404", kc: func(f *fakeKeycloak) { f.dropRole = true }, port: true},
	}
	for _, tc := range cases {
		for _, installed := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/설치 전", true: "/설치 후"}[installed], func(t *testing.T) {
				f := &fakeKeycloak{}
				useFakeKeycloak(t, f)
				f.realm, f.user, f.role, f.assigned = true, installed, installed, installed
				tc.kc(f)
				srv := httptest.NewUnstartedServer(http.StripPrefix(tc.prefix, f))
				if tc.port {
					_ = srv.Listener.Close()
					srv.Listener = listen404(t)
				}
				srv.Start()
				useFakeKeycloakServer(t, srv, tc.prefix)

				code, body := callInitialAdmin(t)
				assert.Equal(t, http.StatusInternalServerError, code)
				assert.Equal(t, "Failed to check existing platform admin", body.Message)
				assert.Empty(t, f.writes)
			})
		}
	}
}

// 실제 404 는 "역할 없음"이다: realm 은 있고 역할이 없으면 설치를 이어가 역할을 만들고 부여한다
func TestFirstInstall_ExistingRealmWithoutRole(t *testing.T) {
	f := &fakeKeycloak{realm: true, user: true}
	useFakeKeycloak(t, f)
	done, err := service.NewKeycloakService().HasPlatformAdminUser(context.Background(), "fake")
	require.NoError(t, err)
	assert.False(t, done)
	assert.Empty(t, f.writes)

	blocked, resp, userID, err := install(t)
	require.False(t, blocked, "%+v", resp)
	require.NoError(t, err)
	assert.Equal(t, "u1", userID)
	assert.Equal(t, 1, f.count("POST /roles"))
	assert.Equal(t, 0, f.count("POST /realm"))
	assert.True(t, f.assigned)
}
