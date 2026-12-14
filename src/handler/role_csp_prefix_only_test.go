package handler

// IAM-BUG-062: cspRoles 의 이름이 mciam- 뿐이면 빈 이름처럼 요청 전체를 400 으로 거절하고 아무것도 저장하지 않는다

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

type prefixOnlyFixture struct {
	db      *gorm.DB
	h       *RoleHandler
	gcp     *model.CspIdpConfig
	aws     *model.CspIdpConfig
	outside *atomic.Int64 // Keycloak·AWS 로 나간 요청 수
}

func newPrefixOnlyFixture(t *testing.T) *prefixOnlyFixture {
	t.Helper()
	f := &prefixOnlyFixture{outside: &atomic.Int64{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.outside.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: "t062", Host: srv.URL, Client: gocloak.NewClient(srv.URL), OIDCClientName: "oidc", OIDCClientID: "oidc", OIDCClientSecret: "x"}
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_MAX_ATTEMPTS", "1")

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&model.RoleMaster{}, &model.RoleSub{}, &model.CspRole{}, &model.RoleMasterCspRoleMapping{},
		&model.CspAccount{}, &model.CspIdpConfig{}, &model.CspPolicy{}, &model.CspRolePolicyMapping{}, &model.Menu{}, &model.RoleMenuMapping{}))
	f.db, f.h = db, NewRoleHandler(db)
	f.gcp = seedSamlIdpConfig(t, db, "gcp", "gcp")
	f.aws = seedAwsManagementConfig(t, db, "aws", "mciam-mgmt")
	f.aws.Config["oidc_provider_arn"] = "arn:aws:iam::111111111111:oidc-provider/kc"
	f.aws.Config["audience"] = "aud"
	require.NoError(t, db.Save(f.aws).Error)
	return f
}

// snapshot 저장 요청이 바꿀 수 있는 행
func (f *prefixOnlyFixture) snapshot(t *testing.T) string {
	t.Helper()
	var (
		roles    []model.RoleMaster
		subs     []model.RoleSub
		csp      []model.CspRole
		mappings []model.RoleMasterCspRoleMapping
		menus    []model.RoleMenuMapping
		out      []string
	)
	for _, dest := range []interface{}{&roles, &subs, &csp, &mappings, &menus} {
		require.NoError(t, f.db.Find(dest).Error)
	}
	for _, r := range roles {
		out = append(out, fmt.Sprintf("role %d %s %s", r.ID, r.Name, r.Description))
	}
	for _, s := range subs {
		out = append(out, fmt.Sprintf("sub %d %s", s.RoleID, s.RoleType))
	}
	for _, c := range csp {
		out = append(out, fmt.Sprintf("csp %d %s %s", c.ID, c.Name, c.Status))
	}
	for _, m := range mappings {
		out = append(out, fmt.Sprintf("mapping %d %d %s", m.RoleID, m.CspRoleID, m.AuthMethod))
	}
	for _, m := range menus {
		out = append(out, fmt.Sprintf("menu %d %s", m.RoleID, m.MenuID))
	}
	return strings.Join(out, "\n")
}

func (f *prefixOnlyFixture) awsItem(name string) string {
	return fmt.Sprintf(`{"cspRoleName":%q,"cspType":"aws","cspIdpConfigId":%d}`, name, f.aws.ID)
}

func TestSaveRole_PrefixOnlyCspRoleName_RejectsWholeRequest(t *testing.T) {
	for name, bad := range map[string]func(*prefixOnlyFixture) string{
		"aws":       func(f *prefixOnlyFixture) string { return f.awsItem("mciam-") },
		"aws 앞뒤 공백": func(f *prefixOnlyFixture) string { return f.awsItem(" mciam- ") },
		"gcp":       func(f *prefixOnlyFixture) string { return samlCspRoleJSON("mciam-", f.gcp.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newPrefixOnlyFixture(t)
			_, created := callRoleSave(t, f.h, http.MethodPost, 0, `{"name":"m","description":"before","roleTypes":["csp"],"cspRoles":[`+samlCspRoleJSON("keep", f.gcp.ID)+`]}`)
			require.NotZero(t, created.ID)
			require.NoError(t, f.db.Create(&model.RoleMenuMapping{RoleID: created.ID, MenuID: "menu-before"}).Error)
			before := f.snapshot(t)
			f.outside.Store(0)
			// 정상 항목(gcp·aws)을 앞뒤에 함께 보낸다
			items := `[` + samlCspRoleJSON("viewer", f.gcp.ID) + `,` + f.awsItem("mciam-viewer") + `,` + bad(f) + `,` + samlCspRoleJSON("last", f.gcp.ID) + `]`

			for _, req := range []struct{ method, body string }{
				{http.MethodPost, `{"name":"new","roleTypes":["csp"],"menuIds":["menu-after"],"cspRoles":` + items + `}`},
				{http.MethodPut, `{"name":"m2","description":"after","roleTypes":["csp","workspace"],"menuIds":["menu-after"],"cspRoles":` + items + `}`},
			} {
				rec, _ := callRoleSave(t, f.h, req.method, created.ID, req.body)
				assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "cspRoles[2]: ")
				assert.Contains(t, rec.Body.String(), "name after")
				assert.Equal(t, before, f.snapshot(t), "%s: 아무것도 바꾸지 않는다", req.method)
			}
			assert.Zero(t, f.outside.Load(), "Keycloak·AWS 를 부르지 않는다")
		})
	}
}

// 저장한 뒤에 나는 오류(AWS 금지 문자, AWS 호출 실패)는 그 항목만 실패하고 Master Role 은 저장된다.
// 위 테스트의 "호출 0회"가 호출을 세지 못해서 나온 결과가 아님도 확인한다
func TestSaveRole_ItemErrorsAfterSaveStillSaveMaster(t *testing.T) {
	f := newPrefixOnlyFixture(t)
	items := `[` + samlCspRoleJSON("mciam-viewer", f.gcp.ID) + `,` + f.awsItem("a/b") + `,` + f.awsItem(strings.Repeat("a", 59)) + `]`
	rec, out := callRoleSave(t, f.h, http.MethodPost, 0, `{"name":"m","roleTypes":["csp"],"cspRoles":`+items+`}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	rs := resultsByName(out.CspRoleResults)
	assert.Equal(t, "registered_and_mapped", rs["mciam-viewer"].Result)
	assert.Equal(t, "invalid_request", rs["mciam-a/b"].ErrorCode)
	assert.Equal(t, "invalid_request", rs["mciam-"+strings.Repeat("a", 59)].ErrorCode)
	assert.Equal(t, int64(1), countMappings(t, f.db, out.ID))
	assert.Zero(t, f.outside.Load())

	rec, out = callRoleSave(t, f.h, http.MethodPut, out.ID, `{"name":"m","roleTypes":["csp"],"cspRoles":[`+samlCspRoleJSON("mciam-viewer", f.gcp.ID)+`,`+f.awsItem("caller")+`]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "csp_error", resultsByName(out.CspRoleResults)["mciam-caller"].ErrorCode, "AWS 호출 실패도 그 항목만 실패한다")
	assert.Positive(t, f.outside.Load(), "정상 이름이면 관리용 자격증명을 발급하려고 호출한다")
}

// 이미 있는 mciam- Role 은 해제하고 삭제할 수 있다
func TestPrefixOnlyCspRole_CanBeUnmappedAndDeleted(t *testing.T) {
	seed := func(t *testing.T) (*prefixOnlyFixture, uint, *model.CspRole) {
		f := newPrefixOnlyFixture(t)
		_, created := callRoleSave(t, f.h, http.MethodPost, 0, `{"name":"m","roleTypes":["csp"],"cspRoles":[`+samlCspRoleJSON("keep", f.gcp.ID)+`]}`)
		require.NotZero(t, created.ID)
		old := &model.CspRole{Name: constants.CspRoleNamePrefix, CspType: "gcp", Status: "created", CspAccountID: &f.gcp.CspAccountID, CspIdpConfigID: &f.gcp.ID}
		require.NoError(t, f.db.Create(old).Error)
		require.NoError(t, f.db.Create(&model.RoleMasterCspRoleMapping{RoleID: created.ID, CspRoleID: old.ID, AuthMethod: constants.AuthMethodSAML}).Error)
		return f, created.ID, old
	}
	mapped := func(t *testing.T, f *prefixOnlyFixture, id uint) bool {
		var n int64
		require.NoError(t, f.db.Model(&model.RoleMasterCspRoleMapping{}).Where("csp_role_id = ?", id).Count(&n).Error)
		return n > 0
	}

	t.Run("다시 저장", func(t *testing.T) {
		f, roleID, old := seed(t)
		before := f.snapshot(t)
		rec, _ := callRoleSave(t, f.h, http.MethodPut, roleID, `{"name":"m","description":"x","roleTypes":["csp"],"cspRoles":[`+
			samlCspRoleJSON("keep", f.gcp.ID)+`,`+samlCspRoleJSON("mciam-", f.gcp.ID)+`]}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, before, f.snapshot(t))

		rec, _ = callRoleSave(t, f.h, http.MethodPut, roleID, `{"name":"m","roleTypes":["csp"],"cspRoles":[]}`)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, mapped(t, f, old.ID), "빈 배열로는 해제되지 않는다 (기존 동작)")

		rec, out := callRoleSave(t, f.h, http.MethodPut, roleID, `{"name":"m","roleTypes":["csp"],"cspRoles":[`+samlCspRoleJSON("keep", f.gcp.ID)+`]}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "unmapped", resultsByName(out.CspRoleResults)[constants.CspRoleNamePrefix].Result)
		assert.False(t, mapped(t, f, old.ID))
	})

	call := func(t *testing.T, h echo.HandlerFunc, body string, id uint) int {
		req := httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		c := authMethodTestEcho().NewContext(req, rec)
		c.SetParamNames("roleId")
		c.SetParamValues(fmt.Sprint(id))
		require.NoError(t, h(c))
		return rec.Code
	}
	t.Run("매핑 해제 API", func(t *testing.T) {
		f, roleID, old := seed(t)
		code := call(t, f.h.RemoveCspRoleMappings, fmt.Sprintf(`{"roleId":"%d","cspRoleId":"%d","authMethod":"SAML"}`, roleID, old.ID), 0)
		assert.Equal(t, http.StatusNoContent, code)
		assert.False(t, mapped(t, f, old.ID))
	})
	t.Run("삭제 API", func(t *testing.T) {
		f, _, old := seed(t)
		assert.Equal(t, http.StatusNoContent, call(t, f.h.DeleteCspRole, "", old.ID))
		assert.False(t, mapped(t, f, old.ID))
		var n int64
		require.NoError(t, f.db.Model(&model.CspRole{}).Where("id = ?", old.ID).Count(&n).Error)
		assert.Zero(t, n)
	})
}

// check 는 해당 항목만 invalid 이고 다른 항목은 그대로 확인한다
func TestCheckCspRoles_PrefixOnlyIsInvalidItem(t *testing.T) {
	f := newPrefixOnlyFixture(t)
	before := f.snapshot(t)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"cspRoles":[`+samlCspRoleJSON("viewer", f.gcp.ID)+`,{"cspRoleName":" mciam- ","cspType":"aws"},`+samlCspRoleJSON("mciam-", f.gcp.ID)+`]}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	require.NoError(t, f.h.CheckCspRoles(echo.New().NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 2, strings.Count(rec.Body.String(), `"status":"invalid"`), rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"cspRoleName":"mciam-viewer"`)
	assert.Equal(t, before, f.snapshot(t))
	assert.Zero(t, f.outside.Load())
}
