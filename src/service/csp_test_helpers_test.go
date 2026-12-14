package service

import (
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/require"
)

// 여러 CSP 테스트가 함께 쓰는 준비 코드

const (
	idpArn  = "arn:aws:iam::123456789012:saml-provider/keycloak"
	roleArn = "arn:aws:iam::123456789012:role/mciam-test"
)

func stdUserRole() *model.EffectiveWorkspaceRole {
	return &model.EffectiveWorkspaceRole{RoleID: 1}
}

func oidcKC() *mockKeycloakForCred {
	tok := &gocloak.JWT{AccessToken: "kc_access_token"}
	return &mockKeycloakForCred{oidcToken: tok}
}

func samlKC() *mockKeycloakForCred {
	return &mockKeycloakForCred{samlAssertion: "base64_saml_assertion"}
}

func req(cspType, authMethod string) *model.CspCredentialRequest {
	return &model.CspCredentialRequest{
		WorkspaceID: "1",
		CspType:     cspType,
		Region:      "ap-northeast-2",
		AuthMethod:  authMethod,
	}
}

func newTestCspRoleService(t *testing.T) *CspRoleService {
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.RoleMasterCspRoleMapping{}))
	return NewCspRoleService(db, &mockKeycloakService{})
}
