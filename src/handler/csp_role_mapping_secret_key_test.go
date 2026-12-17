package handler

// 매핑 API: SECRET_KEY CspRole 은 identifier 가 비어도 매핑된다. OIDC CspRole 은 그대로 400

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddCspRoleMappings_SecretKeyWithoutIdentifiers(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspIdpConfig{}, &model.CspAccount{}))
	h := NewRoleHandler(db)
	acc := &model.CspAccount{Name: "t-sk-map-nhn", CspType: "nhn", IsActive: true}
	require.NoError(t, db.Create(acc).Error)
	sk := &model.CspIdpConfig{Name: "t-sk-map", CspAccountID: acc.ID, AuthMethod: model.AuthMethodSecretKey, IsActive: true,
		Config: map[string]string{"identity_endpoint": "e", "username": "u", "password": "p", "domain_name": "d", "tenant_id": "t"}}
	oidc := &model.CspIdpConfig{Name: "t-oidc-map", CspAccountID: acc.ID, AuthMethod: model.AuthMethodOIDC, IsActive: true}
	require.NoError(t, db.Create(sk).Error)
	require.NoError(t, db.Create(oidc).Error)
	skRole := &model.CspRole{Name: "mciam-t-nhn-secret", CspType: "nhn", Status: "created", CspIdpConfigID: &sk.ID}
	oidcRole := &model.CspRole{Name: "mciam-t-nhn-oidc", CspType: "nhn", Status: "created", CspIdpConfigID: &oidc.ID}
	require.NoError(t, db.Create(skRole).Error)
	require.NoError(t, db.Create(oidcRole).Error)
	master := &model.RoleMaster{Name: "t-sk-map-master"}
	require.NoError(t, db.Create(master).Error)
	// shared cache DB 를 다른 테스트와 함께 쓰므로 만든 행을 지운다
	t.Cleanup(func() {
		db.Where("role_id = ?", master.ID).Delete(&model.RoleMasterCspRoleMapping{})
		db.Delete(&model.RoleMaster{}, master.ID)
		db.Delete(&model.CspRole{}, []uint{skRole.ID, oidcRole.ID})
		db.Delete(&model.CspIdpConfig{}, []uint{sk.ID, oidc.ID})
		db.Delete(&model.CspAccount{}, acc.ID)
	})

	rec := guardCall(t, http.MethodPost, "/api/roles/csp-roles",
		fmt.Sprintf(`{"roleId":"%d","cspRoleId":"%d","authMethod":"SECRET_KEY","cspType":"nhn"}`, master.ID, skRole.ID), nil, h.AddCspRoleMappings)
	assert.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, int64(1), countMappings(t, db, master.ID))

	rec = guardCall(t, http.MethodPost, "/api/roles/csp-roles",
		fmt.Sprintf(`{"roleId":"%d","cspRoleId":"%d","authMethod":"OIDC","cspType":"nhn"}`, master.ID, oidcRole.ID), nil, h.AddCspRoleMappings)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "idp_identifier is empty")
	assert.Equal(t, int64(1), countMappings(t, db, master.ID), "OIDC 는 매핑되지 않는다")
}
