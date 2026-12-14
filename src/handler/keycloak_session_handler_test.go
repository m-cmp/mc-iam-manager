package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionKeycloak realm 조회와 수정만 하는 가짜 Keycloak. 수정 요청의 본문을 그대로 기록한다
type sessionKeycloak struct {
	realm     map[string]interface{}
	puts      []string
	getStatus int
	putStatus int
	ignorePut bool // 204 를 돌려주지만 반영하지 않는다
}

func (k *sessionKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
		_, _ = w.Write([]byte(`{"access_token":"fake","expires_in":60}`))
	case r.URL.Path != "/admin/realms/session-test":
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet:
		if k.getStatus != 0 {
			w.WriteHeader(k.getStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(k.realm)
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		k.puts = append(k.puts, string(body))
		if k.putStatus != 0 {
			w.WriteHeader(k.putStatus)
			return
		}
		if !k.ignorePut {
			_ = json.Unmarshal(body, &k.realm)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func callKeycloakSession(t *testing.T, k *sessionKeycloak, roles []string, method, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	if k.realm == nil {
		k.realm = map[string]interface{}{"realm": "session-test", "accessTokenLifespan": 1800, "ssoSessionIdleTimeout": 1800, "ssoSessionMaxLifespan": 36000, "revokeRefreshToken": false}
	}
	srv := httptest.NewServer(k)
	prev := config.KC
	logs, prevLog := &bytes.Buffer{}, log.Writer()
	log.SetOutput(logs)
	defer func() { config.KC = prev; srv.Close(); log.SetOutput(prevLog) }()
	config.KC = &config.KeycloakConfig{Realm: "session-test", Host: srv.URL, Client: gocloak.NewClient(srv.URL)}
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN", "admin")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD", "pw")

	// main.go 와 같은 미들웨어를 거친다
	e := echo.New()
	g := e.Group("/api/setup", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if roles != nil {
				c.Set("platformRoles", roles)
			}
			c.Set("kcUserId", "user-1")
			return next(c)
		}
	}, middleware.PlatformAdminMiddleware)
	h := NewKeycloakSessionHandler()
	g.GET("/keycloak-session", h.GetKeycloakSession, middleware.PlatformAdminMiddleware)
	g.PUT("/keycloak-session", h.UpdateKeycloakSession, middleware.PlatformAdminMiddleware)
	req := httptest.NewRequest(method, "/api/setup/keycloak-session", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec, logs.String()
}

var sessionAdmin = []string{"platformAdmin"}

func TestKeycloakSession_PlatformAdminOnly(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		k := &sessionKeycloak{}
		rec, _ := callKeycloakSession(t, k, nil, method, `{"ssoSessionIdleTimeout":3600}`)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		rec, _ = callKeycloakSession(t, k, []string{"admin", "viewer"}, method, `{"ssoSessionIdleTimeout":3600}`)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Empty(t, k.puts)
	}
}

func TestGetKeycloakSession(t *testing.T) {
	rec, _ := callKeycloakSession(t, &sessionKeycloak{}, sessionAdmin, http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.EqualValues(t, 1800, got["accessTokenLifespan"])
	assert.EqualValues(t, 1800, got["ssoSessionIdleTimeout"])
	assert.EqualValues(t, 36000, got["ssoSessionMaxLifespan"])
	assert.EqualValues(t, 0, got["clientSessionIdleTimeout"])
	assert.Len(t, got["warnings"], 1, "access token 과 같이 만료되면 알린다")
	assert.NotContains(t, got, "revokeRefreshToken")
}

func TestUpdateKeycloakSession_WritesOnlyIdleAndLogs(t *testing.T) {
	k := &sessionKeycloak{}
	rec, logs := callKeycloakSession(t, k, sessionAdmin, http.MethodPut, `{"ssoSessionIdleTimeout":3600}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{`{"ssoSessionIdleTimeout":3600}`}, k.puts)
	assert.Contains(t, rec.Body.String(), `"previousSsoSessionIdleTimeout":1800`)
	assert.Contains(t, rec.Body.String(), `"changed":true`)
	assert.Contains(t, rec.Body.String(), `"warnings":[]`)
	assert.Contains(t, logs, "SSO Session Idle changed: 1800 -> 3600 by kcUserId=user-1")

	rec, _ = callKeycloakSession(t, k, sessionAdmin, http.MethodPut, `{"ssoSessionIdleTimeout":3600}`)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"changed":false`)
	assert.Len(t, k.puts, 1, "값이 같으면 쓰지 않는다")
}

func TestUpdateKeycloakSession_Range(t *testing.T) {
	for body, status := range map[string]int{
		`{"ssoSessionIdleTimeout":1800}`:  http.StatusBadRequest, // access token 수명과 같음
		`{"ssoSessionIdleTimeout":1801}`:  http.StatusOK,
		`{"ssoSessionIdleTimeout":36000}`: http.StatusOK, // Max 와 같음
		`{"ssoSessionIdleTimeout":36001}`: http.StatusBadRequest,
		`{"ssoSessionIdleTimeout":0}`:     http.StatusBadRequest,
		`{"ssoSessionIdleTimeout":-1}`:    http.StatusBadRequest,
	} {
		k := &sessionKeycloak{}
		rec, _ := callKeycloakSession(t, k, sessionAdmin, http.MethodPut, body)
		assert.Equal(t, status, rec.Code, "%s: %s", body, rec.Body.String())
		if status != http.StatusOK {
			assert.Contains(t, rec.Body.String(), `"errorCode":"invalid_request"`)
			assert.Empty(t, k.puts, body)
		}
	}
}

func TestUpdateKeycloakSession_RejectsOtherInput(t *testing.T) {
	for _, body := range []string{``, `{}`, `[]`, `{"ssoSessionIdleTimeout":"3600"}`, `{"ssoSessionIdleTimeout":3600.5}`, `{"ssoSessionIdleTimeout":null}`,
		`{"ssoSessionIdleTimeout":3600,"accessTokenLifespan":60}`, `{"ssoSessionIdleTimeout":3600}{"ssoSessionIdleTimeout":7200}`} {
		k := &sessionKeycloak{}
		rec, _ := callKeycloakSession(t, k, sessionAdmin, http.MethodPut, body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Empty(t, k.puts, body)
	}
}

func TestUpdateKeycloakSession_KeycloakFailures(t *testing.T) {
	for name, k := range map[string]*sessionKeycloak{
		"조회 실패":             {getStatus: http.StatusForbidden},
		"쓰기 실패":             {putStatus: http.StatusInternalServerError},
		"204 지만 반영되지 않음":    {ignorePut: true},
		"세션 값이 없는 realm 응답": {realm: map[string]interface{}{"realm": "session-test"}},
	} {
		t.Run(name, func(t *testing.T) {
			rec, logs := callKeycloakSession(t, k, sessionAdmin, http.MethodPut, `{"ssoSessionIdleTimeout":3600}`)
			assert.Equal(t, http.StatusBadGateway, rec.Code)
			assert.Contains(t, rec.Body.String(), `"errorCode":"keycloak_error"`)
			assert.NotContains(t, logs, "SSO Session Idle changed")
		})
	}
}
