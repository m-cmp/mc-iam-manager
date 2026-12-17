package service

import (
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateCspRoleForMapping(t *testing.T) {
	cfgID := uint(1)
	okRole := &model.CspRole{ID: 1, Name: "mciam-admin", CspType: "aws", IdpIdentifier: testOidcProviderArn,
		IamIdentifier: "arn:aws:iam::111111111111:role/mciam-admin", CspIdpConfigID: &cfgID}
	oidcCfg := &model.CspIdpConfig{ID: cfgID, AuthMethod: model.AuthMethodOIDC}

	assert.NoError(t, validateCspRoleForMapping(okRole, oidcCfg, constants.AuthMethodOIDC, "aws"))
	assert.NoError(t, validateCspRoleForMapping(okRole, oidcCfg, "", ""), "authMethod 미지정은 OIDC, cspType 미지정은 검사하지 않음")

	assert.True(t, IsCspRoleRequestError(validateCspRoleForMapping(okRole, nil, constants.AuthMethodOIDC, "aws")), "소속 Config 없음")
	assert.True(t, IsCspRoleRequestError(validateCspRoleForMapping(okRole, oidcCfg, constants.AuthMethodSAML, "aws")), "인증 방식 불일치")
	assert.True(t, IsCspRoleRequestError(validateCspRoleForMapping(okRole, oidcCfg, constants.AuthMethodOIDC, "gcp")), "CSP 타입 불일치")

	noIdp := *okRole
	noIdp.IdpIdentifier = ""
	err := validateCspRoleForMapping(&noIdp, oidcCfg, constants.AuthMethodOIDC, "aws")
	require.True(t, IsCspRoleRequestError(err))
	assert.Contains(t, err.Error(), "idp_identifier is empty")

	noIam := *okRole
	noIam.IamIdentifier = ""
	err = validateCspRoleForMapping(&noIam, oidcCfg, constants.AuthMethodOIDC, "aws")
	require.True(t, IsCspRoleRequestError(err))
	assert.Contains(t, err.Error(), "iam_identifier is empty")
}

// TestValidateCspRoleForMapping_LoadsLinkedConfig: 서비스 메서드가 DB 의 소속 Config 를 읽어 검사한다.
func TestValidateCspRoleForMapping_LoadsLinkedConfig(t *testing.T) {
	svc := newTestCspRoleService(t)
	cfg := seedIdpConfig(t, svc.db, "aws-oidc", "aws", model.AuthMethodOIDC, true, map[string]string{})
	linked := &model.CspRole{Name: "mciam-linked", CspType: "aws", IdpIdentifier: testOidcProviderArn, IamIdentifier: "arn:aws:iam::111111111111:role/mciam-linked"}
	applyCspIdpConfig(linked, cfg)
	require.NoError(t, svc.cspRoleRepo.CreateCspRoleRecord(linked))
	legacy := &model.CspRole{Name: "mciam-legacy", CspType: "aws", IdpIdentifier: testOidcProviderArn, IamIdentifier: "arn:aws:iam::111111111111:role/mciam-legacy"}
	require.NoError(t, svc.cspRoleRepo.CreateCspRoleRecord(legacy))

	assert.NoError(t, svc.ValidateCspRoleForMapping(linked.ID, constants.AuthMethodOIDC, "aws"))
	assert.True(t, IsCspRoleRequestError(svc.ValidateCspRoleForMapping(legacy.ID, constants.AuthMethodOIDC, "aws")))
}

// SECRET_KEY 는 identifier 를 쓰지 않으므로 비어 있어도 매핑할 수 있다. OIDC·SAML 은 그대로 거부, 다른 검사는 유지
func TestValidateCspRoleForMapping_SecretKeyWithoutIdentifiers(t *testing.T) {
	cfgID := uint(7)
	empty := &model.CspRole{ID: 7, Name: "mciam-nhn-secret", CspType: "nhn", CspIdpConfigID: &cfgID}
	skCfg := &model.CspIdpConfig{ID: cfgID, AuthMethod: model.AuthMethodSecretKey}

	assert.NoError(t, validateCspRoleForMapping(empty, skCfg, constants.AuthMethodSecretKey, "nhn"))

	for _, m := range []model.AuthMethodType{model.AuthMethodOIDC, model.AuthMethodSAML} {
		cfg := &model.CspIdpConfig{ID: cfgID, AuthMethod: m}
		err := validateCspRoleForMapping(empty, cfg, constants.AuthMethod(m), "nhn")
		require.True(t, IsCspRoleRequestError(err), "%s 는 identifier 가 필요하다", m)
		assert.Contains(t, err.Error(), "idp_identifier is empty")
		assert.Contains(t, err.Error(), "iam_identifier is empty")
	}

	// identifier 이외의 검사는 SECRET_KEY 에도 그대로
	assert.Contains(t, validateCspRoleForMapping(empty, nil, constants.AuthMethodSecretKey, "nhn").Error(), "IdP config is not linked")
	err := validateCspRoleForMapping(empty, &model.CspIdpConfig{ID: cfgID, AuthMethod: model.AuthMethodOIDC}, constants.AuthMethodSecretKey, "nhn")
	assert.Contains(t, err.Error(), "does not match IdP config authMethod")
	assert.NotContains(t, err.Error(), "identifier", "SECRET_KEY 매핑 요청이면 identifier 는 문제로 보지 않는다")
	assert.Contains(t, validateCspRoleForMapping(empty, skCfg, constants.AuthMethodSecretKey, "azure").Error(), "cspType azure does not match")
}

// 서비스 메서드(매핑 API 가 부르는 경로)도 DB 의 SECRET_KEY Config 로 같은 판정을 한다
func TestValidateCspRoleForMapping_SecretKeyFromDB(t *testing.T) {
	svc := newTestCspRoleService(t)
	cfg := seedIdpConfig(t, svc.db, "ncp-sk", "ncp", model.AuthMethodSecretKey, true, map[string]string{"access_key_id": "AK", "secret_access_key": "SK"})
	role := &model.CspRole{Name: "mciam-ncp-secret", CspType: "ncp"}
	applyCspIdpConfig(role, cfg)
	require.NoError(t, svc.cspRoleRepo.CreateCspRoleRecord(role))
	assert.NoError(t, svc.ValidateCspRoleForMapping(role.ID, constants.AuthMethodSecretKey, "ncp"))
}
