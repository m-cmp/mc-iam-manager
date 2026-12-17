package service

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"text/template"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"gorm.io/gorm"
)

// CspRoleService CSP 역할 서비스
type CspRoleService struct {
	db                 *gorm.DB
	cspRoleRepo        *repository.CspRoleRepository
	tempCredentialRepo *repository.TempCredentialRepository
	cspIdpConfigRepo   *repository.CspIdpConfigRepository
	keycloakService    KeycloakService
	// awsRoleClient 테스트에서 AWS IAM 호출을 바꿔 끼울 때만 쓴다 (nil 이면 관리용 자격증명으로 만든 실제 클라이언트)
	awsRoleClient func(cfg *model.CspIdpConfig) (awsRoleAPI, error)
}

// NewCspRoleService 새 CspRoleService 인스턴스 생성
func NewCspRoleService(db *gorm.DB, keycloakService KeycloakService) *CspRoleService {
	return &CspRoleService{
		db:                 db,
		cspRoleRepo:        repository.NewCspRoleRepository(db),
		tempCredentialRepo: repository.NewTempCredentialRepository(db),
		cspIdpConfigRepo:   repository.NewCspIdpConfigRepository(db),
		keycloakService:    keycloakService,
	}
}

// ListCspRolesFromDB DB에 저장된 모든 CspRole 레코드를 조회합니다.
func (s *CspRoleService) ListCspRolesFromDB() ([]*model.CspRole, error) {
	return s.cspRoleRepo.FindAllFromDB()
}

// CreateCspRole CSP 역할을 생성합니다.
// CSP role(클라우드 IAM 역할) + Keycloak client 설정을 추상적으로 처리합니다.
// CSP별 구현은 private 메서드로 디스패치합니다.
func (s *CspRoleService) CreateCspRole(req *model.CreateCspRoleRequest) (*model.CspRole, error) {
	// 1. 이름 정규화·검사 (cspRoles 경로와 같은 규칙). 어긋나면 아무것도 호출하거나 쓰지 않는다
	if err := normalizeCreateCspRoleName(req); err != nil {
		return nil, err
	}
	// 사용자용 saml_client_id 가 관리용 SAML 클라이언트이면 거절한다 (IAM-TECH-058, 쓰기 전)
	if err := s.guardUserSamlClient(req.ExtendedConfig); err != nil {
		return nil, err
	}

	// 관리용 Role(IdP Config role_arn)은 CspRole 로 등록하지 않는다 (409)
	if err := s.GuardNotManagementRole(req.CspRoleName, req.IamIdentifier, "registered as a CSP role"); err != nil {
		return nil, err
	}

	// 2. DB 중복 확인 — status="failed" 레코드는 재시도 허용
	existing, err := s.cspRoleRepo.GetCspRoleByName(req.CspRoleName, req.CspType)
	if err != nil {
		return nil, fmt.Errorf("failed to check existing CSP role: %w", err)
	}
	if existing != nil && existing.Status != "failed" {
		if req.CspType != "aws" {
			return existing, nil
		}
		// AWS 는 DB 레코드만 믿지 않고 GetRole 로 다시 확인한다 (IAM-BUG-051).
		// 있으면 값을 다시 동기화하고, AWS 에서 지워졌으면(NoSuchEntity) 소속 Config 기준으로 다시 만든다.
		// 소속 Config 를 지정하지 않은 요청은 기존 레코드의 Config 를 쓴다.
		if req.CspIdpConfigID == nil && existing.CspIdpConfigID != nil {
			cfgID := *existing.CspIdpConfigID
			req.CspIdpConfigID = &cfgID
		}
	}

	// 3. 소속 IdP Config 확정 (CSP 계정 → IdP Config → CspRole)
	idpConfig, err := s.resolveCspIdpConfig(req)
	if err != nil {
		return nil, err
	}

	// 매핑된 aws Role 을 다시 등록하면서 다른 인증 방식의 Config 로 바꾸지 않는다 (AWS·DB 에 쓰기 전)
	if req.CspType == "aws" {
		if err := s.guardMappedAuthMethod(existing, idpConfig); err != nil {
			return nil, err
		}
	}

	// 4. CSP별 역할 생성 디스패치
	var cspRole *model.CspRole
	switch req.CspType {
	case "aws":
		var api awsRoleAPI
		if api, err = s.awsRoleClientFor(idpConfig); err == nil {
			cspRole, _, err = s.ensureAwsRole(api, req, idpConfig)
		}
	default:
		// AWS 이외 CSP: DB 등록만 수행 (클라우드 역할 생성은 향후 확장)
		// idp/iam identifier는 admin이 CSP 콘솔에서 수동 생성한 리소스의 ARN/이메일을 그대로 등록하는 값이므로
		// 요청에서 받은 값을 반드시 저장해야 한다 (OI-24: 이전에는 여기서 누락되어 항상 빈 값으로 저장됐음).
		cspRole = &model.CspRole{
			Name:          req.CspRoleName,
			Description:   req.Description,
			CspType:       req.CspType,
			Status:        "created",
			IdpIdentifier: req.IdpIdentifier,
			IamIdentifier: req.IamIdentifier,
		}
		// extendedConfig(예: SAML 의 saml_client_id)도 요청 값 그대로 저장한다. 이전에는 빠져 생성 뒤 PUT 이 필요했다.
		// guardUserSamlClient 검사는 위(1)에서 이미 했다.
		if len(req.ExtendedConfig) > 0 {
			cspRole.ExtendedConfig = req.ExtendedConfig
		}
		applyCspIdpConfig(cspRole, idpConfig)
		if err := s.cspRoleRepo.CreateCspRoleRecord(cspRole); err != nil {
			return nil, fmt.Errorf("failed to create CSP role record: %w", err)
		}
	}
	if err != nil {
		return nil, err
	}

	// 5. Keycloak 클라이언트 확인 (aws 는 소속 Config 값도 보므로 Config 를 붙인 사본으로 확인한다)
	checkRole := *cspRole
	if checkRole.CspIdpConfig == nil {
		checkRole.CspIdpConfig = idpConfig
	}
	if kcErr := s.ensureKeycloakClientForCspRole(req, &checkRole); kcErr != nil {
		log.Printf("Warning: Keycloak client check failed for CSP role %s: %v", cspRole.Name, kcErr)
	}

	return cspRole, nil
}

// syncAwsRoleToDb 이미 AWS에 존재하는 역할 정보를 DB에 동기화합니다. (private)
func (s *CspRoleService) syncAwsRoleToDb(newRole *model.CspRole, targetCspRole *iam.GetRoleOutput) (*model.CspRole, error) {
	newRole.Status = "created"
	newRole.IamIdentifier = *targetCspRole.Role.Arn
	newRole.CreateDate = *targetCspRole.Role.CreateDate
	newRole.Path = *targetCspRole.Role.Path
	newRole.IamRoleId = *targetCspRole.Role.RoleId
	if targetCspRole.Role.Description != nil {
		newRole.Description = *targetCspRole.Role.Description
	}
	if targetCspRole.Role.MaxSessionDuration != nil {
		newRole.MaxSessionDuration = targetCspRole.Role.MaxSessionDuration
	}
	if targetCspRole.Role.PermissionsBoundary != nil && targetCspRole.Role.PermissionsBoundary.PermissionsBoundaryArn != nil {
		newRole.PermissionsBoundary = *targetCspRole.Role.PermissionsBoundary.PermissionsBoundaryArn
	}
	if targetCspRole.Role.RoleLastUsed != nil {
		roleLastUsed := &model.RoleLastUsed{}
		if targetCspRole.Role.RoleLastUsed.LastUsedDate != nil {
			roleLastUsed.LastUsedDate = *targetCspRole.Role.RoleLastUsed.LastUsedDate
		}
		if targetCspRole.Role.RoleLastUsed.Region != nil {
			roleLastUsed.Region = *targetCspRole.Role.RoleLastUsed.Region
		}
		newRole.RoleLastUsed = roleLastUsed
	}
	if len(targetCspRole.Role.Tags) > 0 {
		tags := make([]model.Tag, len(targetCspRole.Role.Tags))
		for i, tag := range targetCspRole.Role.Tags {
			if tag.Key != nil && tag.Value != nil {
				tags[i] = model.Tag{
					Key:   *tag.Key,
					Value: *tag.Value,
				}
			}
		}
		newRole.Tags = tags
	}
	if err := s.cspRoleRepo.UpdateCspRoleRecord(newRole); err != nil {
		return nil, fmt.Errorf("failed to update CSP role in database: %v", err)
	}
	return newRole, nil
}

// ensureKeycloakClientForCspRole CSP 역할에 대응하는 Keycloak 클라이언트 설정을 확인합니다. (private)
func (s *CspRoleService) ensureKeycloakClientForCspRole(req *model.CreateCspRoleRequest, role *model.CspRole) error {
	if s.keycloakService == nil {
		return nil
	}

	ctx := context.TODO()

	// AuthMethod에 따라 SAML/OIDC 클라이언트 확인
	switch req.AuthMethod {
	case constants.AuthMethodSAML:
		// SAML 클라이언트 ID 는 env 로 대체하지 않는다. aws 는 CspRole → 소속 Config 순서(발급과 같은 함수), 나머지는 CspRole 값만
		samlClientID, _ := req.ExtendedConfig["saml_client_id"].(string)
		if req.CspType == "aws" {
			id, err := userSamlClientID(&model.CspRole{ID: role.ID, CspType: "aws", ExtendedConfig: req.ExtendedConfig,
				CspIdpConfigID: role.CspIdpConfigID, CspIdpConfig: role.CspIdpConfig})
			if err != nil {
				return fmt.Errorf("extendedConfig.saml_client_id is not set; issuing SAML credentials will fail until it is set (PUT /api/roles/csp/id/%d): %w", role.ID, err)
			}
			samlClientID = id
		}
		if samlClientID == "" {
			// gcp·alibaba·tencent SAML 발급은 saml_client_id 가 꼭 있어야 한다(발급 사전 확인과 같은 규칙)
			if req.CspType == "gcp" || req.CspType == "alibaba" || req.CspType == "tencent" {
				return fmt.Errorf("extendedConfig.saml_client_id is not set; issuing SAML credentials will fail until it is set (PUT /api/roles/csp/id/%d)", role.ID)
			}
			return nil
		}
		// 발급 사전 확인과 같은 기준: gcp 는 클라이언트 존재만, 그 밖은 Role attribute mapper 까지
		check := s.keycloakService.CheckSAMLClientConfig
		if req.CspType == "gcp" {
			check = s.keycloakService.CheckSAMLClientExists
		}
		if _, err := check(ctx, samlClientID); err != nil {
			return fmt.Errorf("SAML client check failed for %s: %w", req.CspType, err)
		}
	case constants.AuthMethodOIDC:
		// OIDC 클라이언트는 공용 mciam 클라이언트를 사용하므로 별도 확인 불필요
		log.Printf("OIDC client for CSP role %s: using shared mciam OIDC client", role.Name)
	}

	return nil
}

// --- AWS 전용 헬퍼 함수 (private) ---

// awsSamlPolicyValues AWS SAML AssumeRole 정책 문서 템플릿에 채울 값
type awsSamlPolicyValues struct {
	SamlProviderArn string
}

// getAwsSamlAssumeRolePolicyDocument SAML federation용 AssumeRole 정책 문서를 반환합니다.
// SAML Provider ARN(req.IdpIdentifier, 사전에 `aws iam create-saml-provider`로 등록된 값)을
// Federated principal로 사용한다. OIDC와 달리 발급자 정보가 env var로 결정되지 않고
// 호출자가 등록한 SAML Provider 하나하나가 곧 신뢰 대상이므로 req에서 직접 받는다.
func getAwsSamlAssumeRolePolicyDocument(req *model.CreateCspRoleRequest) (string, error) {
	const policyTemplate = `{
		"Version": "2012-10-17",
		"Statement": [
			{
				"Effect": "Allow",
				"Principal": {
					"Federated": "{{.SamlProviderArn}}"
				},
				"Action": "sts:AssumeRoleWithSAML",
				"Condition": {
					"StringEquals": {
						"SAML:aud": "https://signin.aws.amazon.com/saml"
					}
				}
			}
		]
	}`

	if req.IdpIdentifier == "" {
		return "", fmt.Errorf("idpIdentifier (SAML provider ARN) is required for SAML CSP role creation")
	}

	values := awsSamlPolicyValues{
		SamlProviderArn: req.IdpIdentifier,
	}

	tmpl, err := template.New("samlPolicy").Parse(policyTemplate)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	err = tmpl.Execute(&buf, values)
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

// applyAwsRoleToModel AWS IAM GetRole 응답을 기존 CspRole 레코드에 반영합니다.
// 레코드를 새로 만들지 않으므로 소속 IdP Config·계정·ExtendedConfig 등 저장된 값은 그대로 남습니다.
func applyAwsRoleToModel(role *model.CspRole, idpIdentifier string, getRoleResult *iam.GetRoleOutput) {
	role.Name = aws.ToString(getRoleResult.Role.RoleName)
	if getRoleResult.Role.Description != nil {
		role.Description = *getRoleResult.Role.Description
	}
	if idpIdentifier != "" {
		role.IdpIdentifier = idpIdentifier
	}
	role.Status = "created"
	if getRoleResult.Role.CreateDate != nil {
		role.CreateDate = *getRoleResult.Role.CreateDate
	}
	role.Path = aws.ToString(getRoleResult.Role.Path)
	role.IamRoleId = aws.ToString(getRoleResult.Role.RoleId)
	role.IamIdentifier = aws.ToString(getRoleResult.Role.Arn)
	if getRoleResult.Role.MaxSessionDuration != nil {
		role.MaxSessionDuration = getRoleResult.Role.MaxSessionDuration
	}
	if getRoleResult.Role.PermissionsBoundary != nil && getRoleResult.Role.PermissionsBoundary.PermissionsBoundaryArn != nil {
		role.PermissionsBoundary = *getRoleResult.Role.PermissionsBoundary.PermissionsBoundaryArn
	}
	if getRoleResult.Role.RoleLastUsed != nil {
		roleLastUsed := &model.RoleLastUsed{}
		if getRoleResult.Role.RoleLastUsed.LastUsedDate != nil {
			roleLastUsed.LastUsedDate = *getRoleResult.Role.RoleLastUsed.LastUsedDate
		}
		if getRoleResult.Role.RoleLastUsed.Region != nil {
			roleLastUsed.Region = *getRoleResult.Role.RoleLastUsed.Region
		}
		role.RoleLastUsed = roleLastUsed
	}
	if len(getRoleResult.Role.Tags) > 0 {
		tags := make([]model.Tag, len(getRoleResult.Role.Tags))
		for i, tag := range getRoleResult.Role.Tags {
			if tag.Key != nil && tag.Value != nil {
				tags[i] = model.Tag{
					Key:   *tag.Key,
					Value: *tag.Value,
				}
			}
		}
		role.Tags = tags
	}
}

// --- 기존 public 메서드 (변경 없음) ---

// GetCspRoleByID ID로 CSP 역할을 조회합니다.
func (s *CspRoleService) GetCspRoleByID(id uint) (*model.CspRole, error) {
	return s.cspRoleRepo.GetRoleByID(id)
}

// UpdateCspRole CSP 역할을 수정합니다.
func (s *CspRoleService) UpdateCspRole(id uint, req *model.CreateCspRoleRequest) error {
	existingRole, err := s.cspRoleRepo.GetRoleByID(id)
	if err != nil {
		return fmt.Errorf("failed to get existing role: %v", err)
	}
	if err := s.guardUserSamlClient(req.ExtendedConfig); err != nil {
		return err
	}
	// 관리용 Role 레코드는 IAM 으로 바꾸지 않고, 다른 레코드를 관리용 Role 로 바꾸는 것도 막는다 (409)
	if err := s.GuardCspRoleNotManagementRole(existingRole, "updated"); err != nil {
		return err
	}
	if err := s.GuardNotManagementRole(req.CspRoleName, req.IamIdentifier, "set as a CSP role"); err != nil {
		return err
	}
	// AWS Role 은 이름을 바꿀 수 없다. 레코드 이름만 바꾸면 실제 Role 과 어긋난다 (IAM-BUG-057, custom 정책 이름 변경 400 과 같은 규칙)
	if req.CspRoleName != "" && req.CspRoleName != existingRole.Name {
		if existingRole.CspType == "aws" {
			return cspRoleRequestErrorf("AWS roles cannot be renamed (CSP role %s); register a new CSP role instead", existingRole.Name)
		}
		existingRole.Name = req.CspRoleName
	}
	if req.Description != "" {
		existingRole.Description = req.Description
	}
	if req.IdpIdentifier != "" {
		existingRole.IdpIdentifier = req.IdpIdentifier
	}
	if req.IamIdentifier != "" {
		existingRole.IamIdentifier = req.IamIdentifier
	}
	if req.IamRoleId != "" {
		existingRole.IamRoleId = req.IamRoleId
	}
	if req.Path != "" {
		existingRole.Path = req.Path
	}
	if len(req.ExtendedConfig) > 0 {
		existingRole.ExtendedConfig = req.ExtendedConfig
	}
	if req.CspIdpConfigID != nil {
		// 소속 Config 지정: 존재·활성·CSP 타입을 확인하고 계정도 그 Config 의 계정으로 맞춘다 (IAM-BUG-057)
		cfg, err := s.cspIdpConfigRepo.GetByID(*req.CspIdpConfigID)
		if err != nil {
			return fmt.Errorf("failed to get IdP config: %w", err)
		}
		if cfg == nil {
			return cspRoleRequestErrorf("cspIdpConfigId %d not found", *req.CspIdpConfigID)
		}
		cspType := ""
		if cfg.CspAccount != nil {
			cspType = cfg.CspAccount.CspType
		}
		if !cfg.IsActive || cspType != existingRole.CspType {
			return cspRoleRequestErrorf("cspIdpConfigId %d does not match CSP role %s (config: active=%t cspType=%s, role cspType=%s)",
				cfg.ID, existingRole.Name, cfg.IsActive, cspType, existingRole.CspType)
		}
		if err := s.guardMappedAuthMethod(existingRole, cfg); err != nil {
			return err
		}
		existingRole.CspIdpConfigID = req.CspIdpConfigID
		accountID := cfg.CspAccountID
		existingRole.CspAccountID = &accountID
	}
	// DB 전용 업데이트로 변경 (기존에는 CspType 무관하게 항상 AWS UpdateRoleDescription을
	// 호출해 GCP/Alibaba 등 비-AWS CspRole 수정 시 항상 실패했다 — SAML ExtendedConfig를
	// 모든 CSP에서 API로 설정 가능하게 하려면 이 경로도 함께 고쳐야 한다).
	return s.cspRoleRepo.UpdateCspRoleRecord(existingRole)
}

// CleanupExpiredCredentials 만료된 임시 자격 증명을 정리합니다.
func (s *CspRoleService) CleanupExpiredCredentials() error {
	return s.tempCredentialRepo.DeleteExpiredCredentials()
}

// CreateCspRoles 복수 CSP 역할을 생성합니다.
// 이름은 처리 전에 모두 검사한다 (뒤 항목의 이름 오류로 400 을 돌려주면서 앞 항목이 남지 않게).
// 이름 외의 오류는 순서대로 처리하다가 멈추므로, 앞에서 처리한 항목은 남는다.
func (s *CspRoleService) CreateCspRoles(req *model.CreateCspRolesRequest) ([]*model.CspRole, error) {
	for i := range req.CspRoles {
		if err := normalizeCreateCspRoleName(&req.CspRoles[i]); err != nil {
			return nil, fmt.Errorf("cspRoles[%d]: %w", i, err)
		}
	}
	for i := range req.CspRoles {
		if err := s.guardUserSamlClient(req.CspRoles[i].ExtendedConfig); err != nil {
			return nil, fmt.Errorf("cspRoles[%d]: %w", i, err)
		}
	}
	if err := s.precheckBatchAuthMethods(req.CspRoles); err != nil {
		return nil, err
	}
	var createdRoles []*model.CspRole
	for _, cspRoleReq := range req.CspRoles {
		createdRole, err := s.CreateCspRole(&cspRoleReq)
		if err != nil {
			return nil, fmt.Errorf("failed to create CSP role '%s': %w", cspRoleReq.CspRoleName, err)
		}
		createdRoles = append(createdRoles, createdRole)
	}
	return createdRoles, nil
}

// 이름으로 cspRole 목록을 조회합니다. 같은이름의 다른 cspType의 cspRole도 조회합니다.
func (s *CspRoleService) GetCspRolesByName(roleName string, cspType string) ([]*model.CspRole, error) {
	roles, err := s.cspRoleRepo.GetCspRolesByName(roleName)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get CSP role by name at GetCspRolesByName: %w", err)
	}
	return roles, nil
}

// ExistCspRoleByName 이름으로 CSP 역할 존재 여부를 확인합니다 (CspRole 테이블에서)
func (s *CspRoleService) ExistCspRoleByName(roleName string) (bool, error) {
	return s.cspRoleRepo.ExistCspRoleByName(roleName)
}

// ExistCspRoleByNameAndType 이름과 type으로 CSP 역할 존재 여부를 확인합니다 (CspRole 테이블에서)
func (s *CspRoleService) ExistCspRoleByNameAndType(roleName string, cspType string) (bool, error) {
	return s.cspRoleRepo.ExistCspRoleByNameAndType(roleName, cspType)
}
