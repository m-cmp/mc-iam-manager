package service

import (
	"fmt"
	"log"
	"strings"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
)

// 관리용 자격증명에 쓸 IdP Config 선택 (IAM-TECH-058). 모든 관리 기능이 이 파일의 함수를 쓴다.
//   - 쓸 수 있는 Config: 활성 aws OIDC(role_arn 있음) 또는 관리용 값 3개가 모두 있는 활성 aws SAML
//   - 자동 선택(계정 단위): OIDC 1개 → OIDC, OIDC 0개이고 SAML 1개 → SAML, 그 밖은 요청 오류
//   - 활성이지만 쓸 수 없는 소속 Config(관리용 값이 빠진 SAML 등)는 같은 계정의 OIDC 1개로만 대신한다
//   - 고른 뒤의 인증이나 AWS 호출이 실패해도 다른 Config 로 바꾸지 않는다
// 하나로 정할 수 없으면 CspRoleRequestError(400 성격), DB 조회 실패는 그 밖의 오류(500 성격)다.

func usableOidcManagementConfig(cfg *model.CspIdpConfig) bool {
	return cfg != nil && cfg.IsActive && cfg.AuthMethod == model.AuthMethodOIDC && cfg.CspAccount != nil &&
		cfg.CspAccount.CspType == "aws" && cfg.Config != nil && cfg.Config["role_arn"] != ""
}

func usableSamlManagementConfig(cfg *model.CspIdpConfig) bool {
	return cfg != nil && cfg.IsActive && isAwsSamlConfig(cfg) && len(missingManagementSamlKeys(cfg)) == 0
}

// usableManagementConfig 관리용 Role 을 assume 할 수 있는 Config 인가
func usableManagementConfig(cfg *model.CspIdpConfig) bool {
	return usableOidcManagementConfig(cfg) || usableSamlManagementConfig(cfg)
}

func describeConfigs(configs []*model.CspIdpConfig) string {
	if len(configs) == 0 {
		return ""
	}
	out := make([]string, 0, len(configs))
	for _, c := range configs {
		out = append(out, fmt.Sprintf("%d (%s)", c.ID, c.Name))
	}
	return ": " + strings.Join(out, ", ")
}

// pickManagementConfig 활성 Config 중에서 자동 선택한다.
// accountID 가 nil 이면 계정을 모르는 경우다. 다른 계정의 SAML 을 고르지 않도록 OIDC 만 본다 (기존 동작).
func pickManagementConfig(active []*model.CspIdpConfig, accountID *uint, oidcOnly bool) (*model.CspIdpConfig, error) {
	var oidc, saml []*model.CspIdpConfig
	for _, cfg := range active {
		if accountID != nil && cfg.CspAccountID != *accountID {
			continue
		}
		switch {
		case usableOidcManagementConfig(cfg):
			oidc = append(oidc, cfg)
		case usableSamlManagementConfig(cfg):
			saml = append(saml, cfg)
		}
	}
	if len(oidc) == 1 {
		return oidc[0], nil
	}
	allowSaml := !oidcOnly && accountID != nil
	if len(oidc) == 0 && allowSaml && len(saml) == 1 {
		return saml[0], nil
	}
	scope := "in total"
	if accountID != nil {
		scope = fmt.Sprintf("for CSP account %d", *accountID)
	}
	found := fmt.Sprintf("%d active aws OIDC IdP configs with role_arn%s", len(oidc), describeConfigs(oidc))
	if !allowSaml {
		return nil, cspRoleRequestErrorf("exactly one is needed, but %s were found %s (SAML IdP configs are not used here)", found, scope)
	}
	return nil, cspRoleRequestErrorf("exactly one is needed, but %s and %d active aws SAML IdP configs with all management values (role_arn, saml_provider_arn, %s)%s were found %s; "+
		"add or activate one, or keep only one of them active (one OIDC config is used before SAML)",
		found, len(saml), configKeyManagementSamlClient, describeConfigs(saml), scope)
}

// accountManagementConfig 계정 단위 자동 선택 (정책 동기화, custom 정책 생성·삭제 등)
func accountManagementConfig(repo *repository.CspIdpConfigRepository, accountID uint) (*model.CspIdpConfig, error) {
	configs, err := repo.GetActiveByAccountID(accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to list IdP configs: %w", err)
	}
	return pickManagementConfig(configs, &accountID, false)
}

// managementConfigFor 소속 Config 로 관리용 자격증명을 발급할 Config 를 정한다.
// 비활성 Config 는 자동 선택한다. 권한을 추가하는 작업은 호출하기 전에 비활성을 거절해야 한다.
func managementConfigFor(repo *repository.CspIdpConfigRepository, cfg *model.CspIdpConfig) (*model.CspIdpConfig, error) {
	if usableManagementConfig(cfg) {
		return cfg, nil
	}
	if cfg == nil {
		return nil, cspRoleRequestErrorf("IdP config is required to call AWS")
	}
	configs, err := repo.GetActiveByAccountID(cfg.CspAccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to list IdP configs: %w", err)
	}
	picked, err := pickManagementConfig(configs, &cfg.CspAccountID, cfg.IsActive)
	if err != nil {
		return nil, fmt.Errorf("IdP config %d (%s) cannot be used for management: %w", cfg.ID, cfg.Name, err)
	}
	log.Printf("[WARN] IdP config %d (%s) cannot be used for management, using %s IdP config %d of the same account", cfg.ID, cfg.Name, picked.AuthMethod, picked.ID)
	return picked, nil
}

// managementConfigForRoles 관련 Role 들의 소속 Config 로 정한다 (custom 정책 문서 조회·수정, AWS Role 조회).
//   - 모든 Role 의 Config 를 먼저 확인한다. 다른 계정의 Config 가 있으면 오류이고, change(권한이 바뀌는 작업)이면 비활성도 오류다
//   - Config 가 모두 같고 활성이면 그 Config(쓸 수 없으면 같은 계정의 OIDC 1개)
//   - 관련 Role 이 없거나, Config 없는 Role 이 있거나, Config 가 다르거나, 비활성(조회만)이면 자동 선택
func managementConfigForRoles(repo *repository.CspIdpConfigRepository, accountID uint, roles []*model.CspRole, change bool) (*model.CspIdpConfig, error) {
	var common *model.CspIdpConfig
	same := len(roles) > 0
	for _, role := range roles {
		if role.CspIdpConfigID == nil {
			same = false
			continue
		}
		cfg, err := repo.GetByID(*role.CspIdpConfigID)
		if err != nil {
			return nil, fmt.Errorf("failed to get IdP config %d: %w", *role.CspIdpConfigID, err)
		}
		if cfg == nil {
			same = false
			continue
		}
		if cfg.CspAccountID != accountID {
			return nil, cspRoleRequestErrorf("the IdP config %d (%s) of CSP role %s belongs to CSP account %d, not %d; correct the cspIdpConfigId of the CSP role with PUT /api/roles/csp/id/%d",
				cfg.ID, cfg.Name, role.Name, cfg.CspAccountID, accountID, role.ID)
		}
		if change && !cfg.IsActive {
			return nil, cspRoleRequestErrorf("the IdP config %d (%s) of CSP role %s is inactive; activate it, set another cspIdpConfigId with PUT /api/roles/csp/id/%d, or detach the policy from the role",
				cfg.ID, cfg.Name, role.Name, role.ID)
		}
		switch {
		case common == nil:
			common = cfg
		case common.ID != cfg.ID:
			same = false
		}
	}
	if same && common.IsActive {
		return managementConfigFor(repo, common)
	}
	return accountManagementConfig(repo, accountID)
}
