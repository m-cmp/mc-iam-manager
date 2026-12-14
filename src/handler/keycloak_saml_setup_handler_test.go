package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/middleware"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// main.go 와 같은 미들웨어를 거친다. 관리자가 아니면 핸들러까지 가지 않는다
func TestSetupKeycloakSaml_RouteAndErrors(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.CspAccount{}, &model.CspIdpConfig{}, &model.CspRole{}, &model.CspSamlRolePair{}))
	prev := config.KC
	t.Cleanup(func() { config.KC = prev })
	config.KC = nil // 핸들러까지 가면 Keycloak 로그인에서 실패해 502 가 된다

	for _, tc := range []struct {
		name   string
		roles  []string
		body   string
		status int
	}{
		{"역할 정보 없음", nil, `{}`, http.StatusUnauthorized},
		{"일반 사용자", []string{"viewer", "admin"}, `{}`, http.StatusForbidden},
		{"platformAdmin, 없는 Config", []string{"platformAdmin"}, `{"cspIdpConfigId":999}`, http.StatusNotFound},
		{"platformAdmin, 잘못된 형식", []string{"platformAdmin"}, `{"cspIdpConfigId":"x"}`, http.StatusBadRequest},
		{"platformAdmin, Keycloak 실패", []string{"platformAdmin"}, ``, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			g := e.Group("/api/setup", func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c echo.Context) error {
					if tc.roles != nil {
						c.Set("platformRoles", tc.roles)
					}
					return next(c)
				}
			}, middleware.PlatformAdminMiddleware)
			g.POST("/keycloak-saml", NewKeycloakSamlSetupHandler(db).SetupKeycloakSaml, middleware.PlatformAdminMiddleware)
			req := httptest.NewRequest(http.MethodPost, "/api/setup/keycloak-saml", strings.NewReader(tc.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.status == http.StatusBadGateway {
				assert.Contains(t, rec.Body.String(), `"result":"failed"`)
			}
		})
	}
}
