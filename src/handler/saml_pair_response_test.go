package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// IAM-TECH-058 3단계: 매핑·CspRole 수정 응답의 사용자용 Role 쌍 결과.
// 테스트에는 Keycloak 설정이 없어 쌍 반영이 실패한다. 그래도 저장은 성공하고 samlPair·warnings 로 알린다

func seedSamlPairRole(t *testing.T, db *gorm.DB, name string, userClient string) (*model.CspRole, *model.CspIdpConfig) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&model.CspSamlRolePair{}))
	account := &model.CspAccount{Name: name + "-account", CspType: "aws", AccountInfo: map[string]string{"account_id": "111111111111"}}
	require.NoError(t, db.Create(account).Error)
	values := map[string]string{"saml_provider_arn": "arn:aws:iam::111111111111:saml-provider/kc"}
	if userClient != "" {
		values["saml_client_id"] = userClient
	}
	cfg := &model.CspIdpConfig{Name: name, CspAccountID: account.ID, AuthMethod: model.AuthMethodSAML, IsActive: true, Config: values}
	require.NoError(t, db.Create(cfg).Error)
	role := &model.CspRole{Name: "mciam-" + name, CspType: "aws", Status: "created", IamIdentifier: "arn:aws:iam::111111111111:role/mciam-" + name,
		IdpIdentifier: "arn:aws:iam::111111111111:saml-provider/kc", CspIdpConfigID: &cfg.ID, CspAccountID: &account.ID,
		ExtendedConfig: map[string]interface{}{"saml_client_id": "urn:amazon:webservices"}}
	require.NoError(t, db.Create(role).Error)
	return role, cfg
}

func TestSamlPairInMappingAndUpdateResponses(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	h := NewRoleHandler(db)
	role, _ := seedSamlPairRole(t, db, "t058s3-new", "user-saml")
	master := &model.RoleMaster{Name: "t058s3-master"}
	require.NoError(t, db.Create(master).Error)

	rec := guardCall(t, http.MethodPost, "/api/roles/csp-roles",
		fmt.Sprintf(`{"roleId":"%d","cspRoleId":"%d","authMethod":"SAML","cspType":"aws"}`, master.ID, role.ID), nil, h.AddCspRoleMappings)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var body struct {
		Message  string                 `json:"message"`
		SamlPair *model.SamlPairOutcome `json:"samlPair"`
		Warnings []string               `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.NotEmpty(t, body.Message)
	require.NotNil(t, body.SamlPair)
	assert.Equal(t, model.SamlPairFailed, body.SamlPair.Status)
	assert.Equal(t, "urn:amazon:webservices", body.SamlPair.SamlClientID, "발급과 같은 공통 함수 결과(CspRole 값)")
	assert.NotEmpty(t, body.Warnings)
	assert.Equal(t, int64(1), countMappings(t, db, master.ID), "쌍이 실패해도 매핑은 저장한다")

	rec = guardCall(t, http.MethodPut, "/api/roles/csp/id/x", `{"description":"changed"}`, map[string]string{"roleId": fmt.Sprint(role.ID)}, h.UpdateCspRole)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var updated map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updated))
	assert.Equal(t, "changed", updated["description"], "Role 필드는 그대로 응답한다")
	assert.Equal(t, role.Name, updated["name"])
	assert.Contains(t, updated, "samlPair")
	assert.Contains(t, updated, "warnings")
}

// 기존 방식(Config 에 saml_client_id 없음) Role 은 응답 형식이 바뀌지 않는다
func TestSamlPairResponsesUnchangedForPasswordGrant(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	h := NewRoleHandler(db)
	role, _ := seedSamlPairRole(t, db, "t058s3-legacy", "")
	master := &model.RoleMaster{Name: "t058s3-legacy-master"}
	require.NoError(t, db.Create(master).Error)

	rec := guardCall(t, http.MethodPost, "/api/roles/csp-roles",
		fmt.Sprintf(`{"roleId":"%d","cspRoleId":"%d","authMethod":"SAML","cspType":"aws"}`, master.ID, role.ID), nil, h.AddCspRoleMappings)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, []string{"message"}, keysOf(body))

	rec = guardCall(t, http.MethodPut, "/api/roles/csp/id/x", `{"description":"changed"}`, map[string]string{"roleId": fmt.Sprint(role.ID)}, h.UpdateCspRole)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var updated map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updated))
	assert.NotContains(t, updated, "samlPair")
	assert.NotContains(t, updated, "warnings")
	var n int64
	require.NoError(t, db.Model(&model.CspSamlRolePair{}).Where("owner_id = ?", role.ID).Count(&n).Error)
	assert.Zero(t, n)
}

func keysOf(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// 재동기화 API: 본문이 없거나 dryRun 을 생략하면 바꾸지 않는다 (trust sync 와 같은 기본값)
func TestSyncSamlRolePairs_DryRunDefault(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspSamlRolePair{}, &model.CspIdpConfig{}))
	h := NewKeycloakSamlSetupHandler(db)
	for body, want := range map[string]bool{``: true, `{}`: true, `{"dryRun":true}`: true, `{"dryRun":false}`: false} {
		rec := guardCall(t, http.MethodPost, "/api/setup/keycloak-saml/role-pairs/sync", body, nil, h.SyncSamlRolePairs)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var res model.SamlPairSyncResult
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
		assert.Equal(t, want, res.DryRun, "body %q", body)
		assert.NotNil(t, res.Items)
	}
	rec := guardCall(t, http.MethodPost, "/api/setup/keycloak-saml/role-pairs/sync", `{"dryRun":"no"}`, nil, h.SyncSamlRolePairs)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// 전환 A: IdP Config 저장 응답. 대상이 되면 samlPairs·warnings 를 덧붙이고(Keycloak 이 없어도 저장은 성공), 아니면 응답이 그대로다
func TestIdpConfigSaveResponseWithSamlPairs(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspSamlRolePair{}, &model.CspIdpConfig{}, &model.CspAccount{}))
	role, cfg := seedSamlPairRole(t, db, "t058a-cfg", "")
	master := &model.RoleMaster{Name: "t058a-master"}
	require.NoError(t, db.Create(master).Error)
	require.NoError(t, db.Create(&model.RoleMasterCspRoleMapping{RoleID: master.ID, CspRoleID: role.ID, AuthMethod: "SAML"}).Error)
	require.NoError(t, db.Model(role).Update("extended_config", nil).Error)
	h := NewCspIdpConfigHandler(db)
	id := map[string]string{"configId": fmt.Sprint(cfg.ID)}

	rec := guardCall(t, http.MethodPut, "/api/csp-idp-configs/id/x", `{"description":"only text"}`, id, h.UpdateCspIdpConfig)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var plain map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &plain))
	assert.NotContains(t, plain, "samlPairs", "대상이 아니면 응답이 그대로다")
	assert.NotContains(t, plain, "warnings")

	body := `{"config":{"saml_provider_arn":"arn:aws:iam::111111111111:saml-provider/kc","saml_client_id":"urn:amazon:webservices"}}`
	rec = guardCall(t, http.MethodPut, "/api/csp-idp-configs/id/x", body, id, h.UpdateCspIdpConfig)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		ID        uint                      `json:"id"`
		Config    map[string]string         `json:"config"`
		SamlPairs []*model.SamlPairSyncItem `json:"samlPairs"`
		Warnings  []string                  `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Equal(t, cfg.ID, out.ID, "Config 필드는 그대로 응답한다")
	assert.Equal(t, "urn:amazon:webservices", out.Config["saml_client_id"], "Keycloak 이 실패해도 저장은 성공")
	require.Len(t, out.SamlPairs, 1)
	assert.Equal(t, model.SamlPairResultFailed, out.SamlPairs[0].Result)
	assert.NotEmpty(t, out.Warnings)
	assert.Contains(t, rec.Body.String(), "role-pairs/sync")
}
