package service

import (
	"fmt"
	"strings"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
)

// ValidateCspRoleForMapping 역할 Master(csp Sub) ↔ CspRole 매핑 전에 대상 CspRole 이 발급에 쓸 수 있는 상태인지 검사한다.
// 소속 IdP Config 가 있고, 매핑 인증 방식·CSP 타입이 그 Config 와 같고, idp/iam identifier 가 채워져 있어야 한다
// (SECRET_KEY 는 identifier 를 쓰지 않아 검사하지 않는다).
func (s *CspRoleService) ValidateCspRoleForMapping(cspRoleID uint, authMethod constants.AuthMethod, cspType string) error {
	role, err := s.cspRoleRepo.GetRoleByID(cspRoleID)
	if err != nil {
		return err
	}
	var cfg *model.CspIdpConfig
	if role.CspIdpConfigID != nil {
		cfg, err = s.cspIdpConfigRepo.GetByID(*role.CspIdpConfigID)
		if err != nil {
			return err
		}
	}
	return validateCspRoleForMapping(role, cfg, authMethod, cspType)
}

func validateCspRoleForMapping(role *model.CspRole, cfg *model.CspIdpConfig, authMethod constants.AuthMethod, cspType string) error {
	if authMethod == "" {
		authMethod = constants.AuthMethodOIDC
	}
	var problems []string
	if cfg == nil {
		problems = append(problems, "IdP config is not linked (csp_idp_config_id)")
	} else if string(cfg.AuthMethod) != string(authMethod) {
		problems = append(problems, fmt.Sprintf("authMethod %s does not match IdP config authMethod %s", authMethod, cfg.AuthMethod))
	}
	if cspType != "" && role.CspType != cspType {
		problems = append(problems, fmt.Sprintf("cspType %s does not match CSP role cspType %s", cspType, role.CspType))
	}
	// SECRET_KEY 는 IdP Config 에 저장된 키를 돌려줄 뿐 두 identifier 를 쓰지 않으므로 비어 있어도 된다 (발급과 같은 규칙)
	if authMethod != constants.AuthMethodSecretKey {
		if role.IdpIdentifier == "" {
			problems = append(problems, "idp_identifier is empty")
		}
		if role.IamIdentifier == "" {
			problems = append(problems, "iam_identifier is empty")
		}
	}
	if len(problems) > 0 {
		return cspRoleRequestErrorf("CSP role %d (%s) cannot be mapped: %s", role.ID, role.Name, strings.Join(problems, "; "))
	}
	return nil
}

// guardMappedAuthMethod 매핑된 Role 의 소속 Config 를 매핑과 다른 인증 방식의 Config 로 바꾸지 못하게 한다 (IAM-TECH-058).
// 매핑이 없거나, 인증 방식이 같거나, Config 가 그대로면 허용한다. 이미 어긋난 데이터는 고치지 않고 readiness 에서 알린다.
// 조회 오류를 "매핑 없음"으로 보지 않는다.
func (s *CspRoleService) guardMappedAuthMethod(role *model.CspRole, cfg *model.CspIdpConfig) error {
	if role == nil || role.ID == 0 || cfg == nil || (role.CspIdpConfigID != nil && *role.CspIdpConfigID == cfg.ID) {
		return nil
	}
	var methods []string
	if err := s.db.Model(&model.RoleMasterCspRoleMapping{}).Where("csp_role_id = ?", role.ID).Distinct().Order("auth_method").Pluck("auth_method", &methods).Error; err != nil {
		return fmt.Errorf("failed to get the mappings of CSP role %d: %w", role.ID, err)
	}
	if other := otherAuthMethods(methods, cfg.AuthMethod); len(other) > 0 {
		return cspRoleRequestErrorf("CSP role %d (%s) is mapped with authMethod %s, so IdP config %d (%s, %s) cannot be set; use an IdP config with the same authMethod, or remove the mapping first",
			role.ID, role.Name, strings.Join(other, ", "), cfg.ID, cfg.Name, cfg.AuthMethod)
	}
	return nil
}

// otherAuthMethods 매핑의 인증 방식 중 Config 와 다른 것 (빈 값은 OIDC 로 본다)
func otherAuthMethods(methods []string, configMethod model.AuthMethodType) []string {
	var other []string
	for _, m := range methods {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m == "" {
			m = string(constants.AuthMethodOIDC)
		}
		if m != string(configMethod) && !containsString(other, m) {
			other = append(other, m)
		}
	}
	return other
}

// precheckBatchAuthMethods batch 의 첫 항목을 처리하기 전에 인증 방식이 어긋나는 항목이 있는지 확인한다.
// 앞 항목이 만들어진 뒤 이 오류로 실패하지 않게 하려는 것이며, Config 를 정할 수 없는 등의 다른 오류는 지금처럼 항목을 처리할 때 난다.
func (s *CspRoleService) precheckBatchAuthMethods(reqs []model.CreateCspRoleRequest) error {
	for i := range reqs {
		req := reqs[i] // 검사하면서 요청을 바꾸지 않는다
		if req.CspType != "aws" {
			continue
		}
		existing, err := s.cspRoleRepo.GetCspRoleByName(req.CspRoleName, req.CspType)
		if err != nil {
			return fmt.Errorf("cspRoles[%d]: failed to check existing CSP role: %w", i, err)
		}
		if existing == nil {
			continue
		}
		if req.CspIdpConfigID == nil && existing.Status != "failed" {
			req.CspIdpConfigID = existing.CspIdpConfigID
		}
		cfg, err := s.resolveCspIdpConfig(&req)
		if err != nil {
			continue
		}
		if err := s.guardMappedAuthMethod(existing, cfg); err != nil {
			return fmt.Errorf("cspRoles[%d]: %w", i, err)
		}
	}
	return nil
}
