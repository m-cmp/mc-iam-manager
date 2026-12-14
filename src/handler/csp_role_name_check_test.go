package handler

// IAM-BUG-062: 이름이 틀리면 400 이고 DB 에 쓰지 않는다. 실제 HTTP 로 확인한다.
// IdP Config 를 넣지 않으므로 이름 검사를 통과해도 AWS 를 호출할 수 없다

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateCspRoleAPI_InvalidNameReturns400(t *testing.T) {
	db := setupCspRoleMasterTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspAccount{}, &model.CspIdpConfig{}))
	var configs, before int64
	require.NoError(t, db.Model(&model.CspIdpConfig{}).Where("is_active = ?", true).Count(&configs).Error)
	require.Zero(t, configs, "AWS 를 호출할 수 있는 Config 가 없어야 한다")
	require.NoError(t, db.Model(&model.CspRole{}).Count(&before).Error)

	h := NewRoleHandler(db)
	e := newTestValidatorEcho()
	e.POST("/api/roles/csp", h.CreateCspRole)
	e.POST("/api/roles/csp/batch", h.CreateCspRoles)
	srv := httptest.NewServer(e)
	defer srv.Close()

	long := strings.Repeat("a", 59)
	cases := []struct{ name, path, body, msg string }{
		{"단건: 이름 없음", "/api/roles/csp", `{"cspType":"aws"}`, "cspRoleName is required"},
		{"단건: 공백", "/api/roles/csp", `{"cspType":"aws","cspRoleName":"  "}`, "cspRoleName is required"},
		{"단건: 접두사만", "/api/roles/csp", `{"cspType":"aws","cspRoleName":" mciam- "}`, "name after"},
		{"단건: 다른 CSP 의 접두사만", "/api/roles/csp", `{"cspType":"gcp","cspRoleName":"mciam-"}`, "name after"},
		{"batch: 뒤 항목이 접두사만", "/api/roles/csp/batch", `{"cspRoles":[{"cspType":"gcp","cspRoleName":"t062-ok"},{"cspType":"gcp","cspRoleName":"mciam-"}]}`, "cspRoles[1]: "},
		{"단건: 접두사를 붙여 65자", "/api/roles/csp", `{"cspType":"aws","cspRoleName":"` + long + `"}`, "invalid AWS role name"},
		{"단건: 금지 문자", "/api/roles/csp", `{"cspType":"aws","cspRoleName":"a/b"}`, "invalid AWS role name"},
		{"단건: 다른 CSP 의 빈 이름", "/api/roles/csp", `{"cspType":"gcp","cspRoleName":""}`, "cspRoleName is required"},
		{"batch: 뒤 항목의 이름 없음", "/api/roles/csp/batch", `{"cspRoles":[{"cspType":"gcp","cspRoleName":"t062-ok"},{"cspType":"aws"}]}`, "cspRoles[1]: cspRoleName is required"},
		{"batch: 뒤 항목의 금지 문자", "/api/roles/csp/batch", `{"cspRoles":[{"cspType":"gcp","cspRoleName":"t062-ok"},{"cspType":"aws","cspRoleName":"a/b"}]}`, "cspRoles[1]: invalid AWS role name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Post(srv.URL+tc.path, "application/json", strings.NewReader(tc.body))
			require.NoError(t, err)
			defer resp.Body.Close()
			var body map[string]string
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Contains(t, body["error"], tc.msg)
			assert.Len(t, body, 1, "같은 API 의 다른 400 처럼 error 만 있다")
			var after int64
			require.NoError(t, db.Model(&model.CspRole{}).Count(&after).Error)
			assert.Equal(t, before, after, "DB 에 쓰지 않는다")
		})
	}
}
