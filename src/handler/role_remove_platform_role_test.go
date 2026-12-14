package handler

// 플랫폼 역할 회수: Keycloak 에 사용자가 없다고 확인될 때만 건너뛰고, 다른 실패에서는 DB 를 원래대로 되돌린다.
// Keycloak HTTP 서버와 DB(SQLite)만 테스트용이고 핸들러·서비스는 실제 코드다

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const revokeKcID = "kc-user-1"

type kcReply struct {
	status int
	body   string
	drop   bool
}

// revokeKeycloak 첫 사용자 조회(핸들러의 사용자 정보)는 성공하고, 두 번째 조회부터 recheckUser 로 답한다.
// 역할 검색은 첫 번째가 roles, 두 번째가 recheckRoles 다
type revokeKeycloak struct {
	mu                                       sync.Mutex
	roles, remove, recheckUser, recheckRoles kcReply
	userCalls, roleCalls                     int
	calls                                    []string
}

func (k *revokeKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	answer := func(a kcReply) {
		if a.drop {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}
	if strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token") {
		answer(kcReply{status: 200, body: `{"access_token":"fake","expires_in":60}`})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/admin/realms/"+installTestRealm)
	k.calls = append(k.calls, r.Method+" "+path)
	switch {
	case r.Method == http.MethodDelete && path == "/users/"+revokeKcID+"/role-mappings/realm":
		answer(k.remove)
	case r.Method == http.MethodGet && path == "/roles":
		k.roleCalls++
		if k.roleCalls == 1 {
			answer(k.roles)
		} else {
			answer(k.recheckRoles)
		}
	case r.Method == http.MethodGet && path == "/users/"+revokeKcID:
		k.userCalls++
		if k.userCalls == 1 {
			answer(kcReply{status: 200, body: `{"id":"` + revokeKcID + `","username":"u"}`})
		} else {
			answer(k.recheckUser)
		}
	default:
		answer(kcReply{status: http.StatusTeapot, body: "{}"})
	}
}

type revokeFixture struct {
	db       *gorm.DB
	h        *RoleHandler
	user     model.User
	role     model.RoleMaster
	original *model.UserPlatformRole
	failOn   string // delete | create: 배정 테이블의 그 작업을 실패시킨다
}

func newRevokeFixture(t *testing.T, kcID string, assigned bool) *revokeFixture {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.NewReplacer("/", "_", " ", "_", ",", "_", "%", "_", "?", "_", "#", "_").Replace(t.Name()))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.RoleMaster{}, &model.RoleSub{}, &model.UserPlatformRole{}))
	f := &revokeFixture{db: db, user: model.User{KcId: kcID, Username: "u"}, role: model.RoleMaster{Name: "operator"}}
	require.NoError(t, db.Create(&f.user).Error)
	require.NoError(t, db.Create(&f.role).Error)
	require.NoError(t, db.Create(&model.RoleSub{RoleID: f.role.ID, RoleType: constants.RoleTypePlatform}).Error)
	if assigned {
		f.original = &model.UserPlatformRole{UserID: f.user.ID, RoleID: f.role.ID, Username: "kept", CreatedAt: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)}
		require.NoError(t, db.Omit("User", "Role").Create(f.original).Error)
	}
	fail := func(op string) func(*gorm.DB) {
		return func(tx *gorm.DB) {
			if f.failOn == op && tx.Statement.Table == (model.UserPlatformRole{}).TableName() {
				_ = tx.AddError(errors.New("injected " + op + " failure"))
			}
		}
	}
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:fail_delete", fail("delete")))
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_create", fail("create")))
	f.h = NewRoleHandler(db)
	return f
}

func (f *revokeFixture) call(t *testing.T) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/roles/unassign/platform-role",
		strings.NewReader(fmt.Sprintf(`{"userId":"%d","roleId":"%d"}`, f.user.ID, f.role.ID)))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	require.NoError(t, f.h.RemovePlatformRole(echo.New().NewContext(req, rec)))
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body["error"]
}

func (f *revokeFixture) rows(t *testing.T) []model.UserPlatformRole {
	t.Helper()
	var rows []model.UserPlatformRole
	require.NoError(t, f.db.Find(&rows).Error)
	return rows
}

// requireOriginal DB 배정이 요청 전과 같다 (있었으면 생성 시각까지 같고, 없었으면 새로 만들지 않는다)
func (f *revokeFixture) requireOriginal(t *testing.T) {
	t.Helper()
	rows := f.rows(t)
	if f.original == nil {
		assert.Empty(t, rows, "없던 배정을 만들지 않는다")
		return
	}
	require.Len(t, rows, 1)
	assert.Equal(t, f.original.UserID, rows[0].UserID)
	assert.Equal(t, f.original.RoleID, rows[0].RoleID)
	assert.Equal(t, f.original.Username, rows[0].Username)
	assert.True(t, f.original.CreatedAt.Equal(rows[0].CreatedAt), "생성 시각 %v", rows[0].CreatedAt)
}

func TestRemovePlatformRole_KeycloakResults(t *testing.T) {
	const (
		exact    = `[{"id":"r1","name":"operator"}]`
		similar  = `[{"id":"r2","name":"operator-2"},{"id":"r3","name":"Operator"}]`
		sameUser = `{"id":"` + revokeKcID + `","username":"u"}`
	)
	found, gone := kcReply{status: 200, body: exact}, kcReply{status: 404, body: `{"error":"Role not found"}`}
	noUser := kcReply{status: 404, body: `{"error":"User not found"}`}
	user := kcReply{status: 200, body: sameUser}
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
		kc     *revokeKeycloak
		ok     bool
		prefix string
		port   bool
		// noRemove 역할 매핑 삭제를 호출하지 않아야 한다
		noRemove bool
	}{
		{name: "매핑 삭제 204", kc: &revokeKeycloak{roles: found, remove: kcReply{status: 204}}, ok: true},
		{name: "realm 역할이 원래 없음", kc: &revokeKeycloak{roles: kcReply{status: 200, body: "[]"}}, ok: true},
		{name: "비슷한 이름의 역할만 있음", kc: &revokeKeycloak{roles: kcReply{status: 200, body: similar}}, ok: true},
		{name: "사용자 없음을 다시 조회해 확인", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: noUser}, ok: true},
		{name: "그 사이 역할이 지워짐", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: kcReply{status: 200, body: "[]"}}, ok: true},
		{name: "그 사이 지워지고 비슷한 이름만 남음", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: kcReply{status: 200, body: similar}}, ok: true},

		{name: "삭제 404, 사용자와 역할이 모두 있음", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: found}},
		{name: "삭제 404, 다시 조회한 사용자 ID 가 다름", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: kcReply{status: 200, body: `{"id":"other"}`}, recheckRoles: kcReply{status: 200, body: "[]"}}},
		{name: "삭제 404, 다시 조회한 사용자 ID 가 없음", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: kcReply{status: 200, body: `{}`}, recheckRoles: kcReply{status: 200, body: "[]"}}},
		{name: "삭제 404, 사용자 재조회 응답이 배열", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: kcReply{status: 200, body: `[` + sameUser + `]`}}},
		{name: "삭제 404, 사용자 재조회 403", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: kcReply{status: 403, body: `{"error":"User not found 404"}`}}},
		{name: "삭제 404, 사용자 재조회 연결 끊김", kc: &revokeKeycloak{roles: found, remove: noUser, recheckUser: kcReply{drop: true}}},
		{name: "삭제 404, 역할 재조회 404", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: kcReply{status: 404, body: `{"error":"Realm not found."}`}}},
		{name: "삭제 404, 역할 재조회 500", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: kcReply{status: 500, body: "{}"}}},
		{name: "삭제 404, 역할 재조회 응답이 null", kc: &revokeKeycloak{roles: found, remove: gone, recheckUser: user, recheckRoles: kcReply{status: 200, body: "null"}}},
		{name: "첫 역할 조회 응답이 null", kc: &revokeKeycloak{roles: kcReply{status: 200, body: "null"}}, noRemove: true},
		{name: "첫 역할 조회 응답이 객체", kc: &revokeKeycloak{roles: kcReply{status: 200, body: `{"id":"r1","name":"operator"}`}}, noRemove: true},
		{name: "첫 역할 조회 응답이 문자열", kc: &revokeKeycloak{roles: kcReply{status: 200, body: `"operator"`}}, noRemove: true},
		{name: "역할 조회 404(realm 없음)", kc: &revokeKeycloak{roles: kcReply{status: 404, body: `{"error":"Realm not found."}`}}},
		{name: "역할 조회 500, 본문에 404", kc: &revokeKeycloak{roles: kcReply{status: 500, body: `{"errorMessage":"upstream 404"}`}}},
		{name: "삭제 500, 본문에 404", kc: &revokeKeycloak{roles: found, remove: kcReply{status: 500, body: `{"errorMessage":"upstream 404"}`}}},
		{name: "삭제 500, 본문에 User not found", kc: &revokeKeycloak{roles: found, remove: kcReply{status: 500, body: `{"errorMessage":"User not found"}`}}},
		{name: "삭제 403", kc: &revokeKeycloak{roles: found, remove: kcReply{status: 403, body: "{}"}}},
		{name: "삭제 중 연결 끊김", kc: &revokeKeycloak{roles: found, remove: kcReply{drop: true}}},
		{name: "삭제 중 연결 끊김, 주소에 404", kc: &revokeKeycloak{roles: found, remove: kcReply{drop: true}}, prefix: "/kc404"},
		{name: "삭제 중 연결 끊김, 포트에 404", kc: &revokeKeycloak{roles: found, remove: kcReply{drop: true}}, port: true},
	}
	for _, tc := range cases {
		for _, assigned := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/배정=%t", tc.name, assigned), func(t *testing.T) {
				kc := &revokeKeycloak{roles: tc.kc.roles, remove: tc.kc.remove, recheckUser: tc.kc.recheckUser, recheckRoles: tc.kc.recheckRoles}
				srv := httptest.NewUnstartedServer(http.StripPrefix(tc.prefix, kc))
				if tc.port {
					_ = srv.Listener.Close()
					srv.Listener = listen404(t)
				}
				srv.Start()
				useFakeKeycloakServer(t, srv, tc.prefix)
				f := newRevokeFixture(t, revokeKcID, assigned)
				code, msg := f.call(t)
				if tc.ok {
					assert.Equal(t, http.StatusOK, code, msg)
					assert.Empty(t, f.rows(t))
					return
				}
				assert.Equal(t, http.StatusInternalServerError, code)
				assert.NotEmpty(t, msg)
				f.requireOriginal(t)
				if tc.noRemove {
					kc.mu.Lock()
					defer kc.mu.Unlock()
					for _, c := range kc.calls {
						assert.NotContains(t, c, "DELETE", "Keycloak 을 바꾸지 않는다")
					}
				}
			})
		}
	}
}

// kc_id 가 비어 있으면 회수를 확인할 수 없으므로 Keycloak 을 부르거나 DB 를 바꾸기 전에 거절한다
func TestRemovePlatformRole_EmptyKcID(t *testing.T) {
	for _, kcID := range []string{"", "  ", "\t\n"} {
		t.Run(fmt.Sprintf("%q", kcID), func(t *testing.T) {
			kc := &revokeKeycloak{roles: kcReply{status: 200, body: `[{"id":"r1","name":"operator"}]`}}
			useFakeKeycloakServer(t, httptest.NewServer(kc), "")
			f := newRevokeFixture(t, kcID, true)
			code, msg := f.call(t)
			assert.Equal(t, http.StatusInternalServerError, code)
			assert.Contains(t, msg, "kc_id")
			f.requireOriginal(t)
			kc.mu.Lock()
			defer kc.mu.Unlock()
			assert.Empty(t, kc.calls, "Keycloak 을 부르지 않는다")
		})
	}
}

func TestRemovePlatformRole_DBFailures(t *testing.T) {
	newKC := func(t *testing.T) *revokeKeycloak {
		kc := &revokeKeycloak{roles: kcReply{status: 200, body: `[{"id":"r1","name":"operator"}]`},
			remove: kcReply{status: 500, body: `{"errorMessage":"BODY-MARKER"}`}}
		useFakeKeycloakServer(t, httptest.NewServer(kc), "")
		return kc
	}
	t.Run("배정 확인·삭제 실패면 Keycloak 을 바꾸지 않는다", func(t *testing.T) {
		kc := newKC(t)
		f := newRevokeFixture(t, revokeKcID, true)
		f.failOn = "delete"
		code, _ := f.call(t)
		assert.Equal(t, http.StatusInternalServerError, code)
		f.requireOriginal(t)
		kc.mu.Lock()
		defer kc.mu.Unlock()
		for _, c := range kc.calls {
			assert.False(t, strings.HasPrefix(c, http.MethodDelete), c)
		}
	})
	t.Run("되돌리기 실패면 어느 쪽이 남았는지 알린다", func(t *testing.T) {
		newKC(t)
		f := newRevokeFixture(t, revokeKcID, true)
		f.failOn = "create"
		logs := captureHandlerLog(t)
		code, msg := f.call(t)
		assert.Equal(t, http.StatusInternalServerError, code)
		assert.Contains(t, msg, "DB")
		assert.Contains(t, msg, "Keycloak")
		assert.NotContains(t, msg, "BODY-MARKER")
		assert.NotContains(t, msg, revokeKcID)
		assert.Empty(t, f.rows(t))
		assert.Contains(t, logs.String(), "[ERROR] RemovePlatformRole: rollback failed")
	})
	t.Run("되돌리는 동안 새 배정이 생기면 덮어쓰지 않는다", func(t *testing.T) {
		kc := newKC(t)
		f := newRevokeFixture(t, revokeKcID, true)
		newer := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				assert.NoError(t, f.db.Omit("User", "Role").Create(&model.UserPlatformRole{UserID: f.user.ID, RoleID: f.role.ID, CreatedAt: newer}).Error)
			}
			kc.ServeHTTP(w, r)
		})
		useFakeKeycloakServer(t, httptest.NewServer(handler), "")
		code, msg := f.call(t)
		assert.Equal(t, http.StatusInternalServerError, code)
		assert.NotContains(t, msg, "DB 에서는 제거됐지만", "새 배정이 남아 있으므로 되돌리기 실패로 알리지 않는다")
		rows := f.rows(t)
		require.Len(t, rows, 1)
		assert.True(t, newer.Equal(rows[0].CreatedAt))
	})
}

func captureHandlerLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
