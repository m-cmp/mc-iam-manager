package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"gorm.io/gorm"
)

// CspAccountService CSP 계정 서비스
type CspAccountService struct {
	db               *gorm.DB
	cspAccountRepo   *repository.CspAccountRepository
	cspIdpConfigRepo *repository.CspIdpConfigRepository
	cspPolicyRepo    *repository.CspPolicyRepository
	cspRoleRepo      *repository.CspRoleRepository
	awsCredService   AwsCredentialService
	// trustVerifier AWS provider·신뢰 정책 확인 (관리용 자격증명, IAM-TECH-045 M2). nil 이면 CspRoleService
	trustVerifier valTrustVerifier
}

func (s *CspAccountService) resolveTrustVerifier() valTrustVerifier {
	if s.trustVerifier != nil {
		return s.trustVerifier
	}
	return NewCspRoleService(s.db, NewKeycloakService())
}

// NewCspAccountService 새 CspAccountService 인스턴스 생성
func NewCspAccountService(db *gorm.DB) *CspAccountService {
	return &CspAccountService{
		db:               db,
		cspAccountRepo:   repository.NewCspAccountRepository(db),
		cspIdpConfigRepo: repository.NewCspIdpConfigRepository(db),
		cspPolicyRepo:    repository.NewCspPolicyRepository(db),
		cspRoleRepo:      repository.NewCspRoleRepository(db),
		awsCredService:   NewAwsCredentialService(),
	}
}

// CreateCspAccount CSP 계정 생성
func (s *CspAccountService) CreateCspAccount(req *model.CreateCspAccountRequest) (*model.CspAccount, error) {
	// 이름 중복 확인
	exists, err := s.cspAccountRepo.ExistsByNameAndCspType(req.Name, req.CspType)
	if err != nil {
		return nil, fmt.Errorf("failed to check CSP account existence: %w", err)
	}
	if exists {
		return nil, fmt.Errorf("CSP account with name '%s' and type '%s' already exists", req.Name, req.CspType)
	}

	// region: 호출에 region 이 필수인 CSP 는 생성 시 필수, 값이 있으면 형식 검증 (IAM-BUG-065)
	if err := validateAccountRegion(req.AccountInfo); err != nil {
		return nil, err
	}

	// CSP 계정 생성
	account := &model.CspAccount{
		Name:        req.Name,
		CspType:     req.CspType,
		AccountInfo: req.AccountInfo,
		IsActive:    true,
		Description: req.Description,
	}

	if err := s.cspAccountRepo.Create(account); err != nil {
		return nil, fmt.Errorf("failed to create CSP account: %w", err)
	}

	log.Printf("Created CSP account: %s (type: %s)", account.Name, account.CspType)
	return account, nil
}

// GetCspAccountByID ID로 CSP 계정 조회
func (s *CspAccountService) GetCspAccountByID(id uint) (*model.CspAccount, error) {
	account, err := s.cspAccountRepo.GetByID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("CSP account not found with ID: %d", id)
	}
	return account, nil
}

// GetCspAccountByName 이름으로 CSP 계정 조회
func (s *CspAccountService) GetCspAccountByName(name string) (*model.CspAccount, error) {
	account, err := s.cspAccountRepo.GetByName(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}
	return account, nil
}

// ListCspAccounts CSP 계정 목록 조회
func (s *CspAccountService) ListCspAccounts(filter *model.CspAccountFilter) ([]*model.CspAccount, error) {
	accounts, err := s.cspAccountRepo.List(filter)
	if err != nil {
		return nil, fmt.Errorf("failed to list CSP accounts: %w", err)
	}
	return accounts, nil
}

// UpdateCspAccount CSP 계정 수정
func (s *CspAccountService) UpdateCspAccount(id uint, req *model.UpdateCspAccountRequest) (*model.CspAccount, error) {
	// 기존 계정 조회
	account, err := s.cspAccountRepo.GetByID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("CSP account not found with ID: %d", id)
	}

	// 필드 업데이트
	if req.Name != "" {
		// 이름 변경 시 중복 확인
		if req.Name != account.Name {
			exists, err := s.cspAccountRepo.ExistsByNameAndCspType(req.Name, account.CspType)
			if err != nil {
				return nil, fmt.Errorf("failed to check CSP account existence: %w", err)
			}
			if exists {
				return nil, fmt.Errorf("CSP account with name '%s' already exists", req.Name)
			}
		}
		account.Name = req.Name
	}
	if req.AccountInfo != nil {
		// region 키가 없으면 기존 값을 보존한다 (IAM-TECH-046 ① 중 region 만 선처리, IAM-BUG-065).
		// 빈 문자열("region": "")은 명시적 삭제로 본다. 나머지 키는 지금처럼 통째로 바꾼다
		info := make(map[string]string, len(req.AccountInfo)+1)
		for k, v := range req.AccountInfo {
			info[k] = v
		}
		if _, ok := info["region"]; !ok {
			if prev := account.GetRegion(); prev != "" {
				info["region"] = prev
			}
		}
		if strings.TrimSpace(info["region"]) == "" {
			delete(info, "region")
		}
		if err := validateAccountRegion(info); err != nil {
			return nil, err
		}
		account.AccountInfo = info
	}
	if req.IsActive != nil {
		account.IsActive = *req.IsActive
	}
	if req.Description != "" {
		account.Description = req.Description
	}

	if err := s.cspAccountRepo.Update(account); err != nil {
		return nil, fmt.Errorf("failed to update CSP account: %w", err)
	}

	log.Printf("Updated CSP account: %s (ID: %d)", account.Name, account.ID)
	return account, nil
}

// DeleteCspAccount CSP 계정 삭제
func (s *CspAccountService) DeleteCspAccount(id uint) error {
	// 계정 존재 확인
	exists, err := s.cspAccountRepo.ExistsByID(id)
	if err != nil {
		return fmt.Errorf("failed to check CSP account existence: %w", err)
	}
	if !exists {
		return fmt.Errorf("CSP account not found with ID: %d", id)
	}

	// 연관된 IDP 설정 확인
	idpCount, err := s.cspIdpConfigRepo.CountByAccountID(id)
	if err != nil {
		return fmt.Errorf("failed to count IDP configs: %w", err)
	}
	if idpCount > 0 {
		return fmt.Errorf("cannot delete CSP account: %d IDP configs are associated", idpCount)
	}

	// 연관된 정책 확인
	policyCount, err := s.cspPolicyRepo.CountByAccountID(id)
	if err != nil {
		return fmt.Errorf("failed to count policies: %w", err)
	}
	if policyCount > 0 {
		return fmt.Errorf("cannot delete CSP account: %d policies are associated", policyCount)
	}

	if err := s.cspAccountRepo.Delete(id); err != nil {
		return fmt.Errorf("failed to delete CSP account: %w", err)
	}

	log.Printf("Deleted CSP account with ID: %d", id)
	return nil
}

// ValidateCspAccount CSP 계정 인프라 검증 — 연결된 CspRole의 IDP/IAM 설정을 실제 CSP API로 확인
func (s *CspAccountService) ValidateCspAccount(ctx context.Context, id uint) (*model.CspAccountValidationResponse, error) {
	account, err := s.cspAccountRepo.GetByID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("CSP account not found with ID: %d", id)
	}

	// CSP 타입별 AccountInfo 필수 필드 검증 (역할 조회보다 먼저 수행)
	if err := validateAccountInfo(account); err != nil {
		return nil, err
	}

	roles, err := s.cspRoleRepo.GetByCspAccountID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP roles: %w", err)
	}
	if len(roles) == 0 {
		// AccountInfo 검증은 통과했으나 연결된 CspRole이 없는 경우 —
		// 더 이상 하드 에러가 아니라, 검증할 역할이 없다는 의미로 빈 결과를 반환한다.
		return &model.CspAccountValidationResponse{
			AccountID:   account.ID,
			AccountName: account.Name,
			CspType:     account.CspType,
			Results:     []model.CspAccountValidationResult{},
		}, nil
	}

	resp := &model.CspAccountValidationResponse{
		AccountID:   account.ID,
		AccountName: account.Name,
		CspType:     account.CspType,
		Results:     make([]model.CspAccountValidationResult, 0, len(roles)),
	}

	for _, role := range roles {
		result := s.validateCspRole(ctx, role)
		resp.Results = append(resp.Results, result)
	}

	log.Printf("Validated CSP account: %s (ID: %d), roles: %d", account.Name, account.ID, len(roles))
	return resp, nil
}

// validateAccountInfo CSP 타입별 CspAccount.AccountInfo 필수 필드 검증
//
// 새로운 CSP 타입을 지원하려면 이 switch 문에 case를 추가하기만 하면 된다
// (구조 변경 불필요). 아직 필드 검증이 구현되지 않은 CSP 타입은 no-op(nil)으로
// 통과시키며, 목록에 없는 타입은 unsupported 에러를 반환한다.
func validateAccountInfo(account *model.CspAccount) error {
	switch account.CspType {
	case "alibaba":
		if account.GetAlibabaAccountID() == "" {
			return fmt.Errorf("Alibaba account_id is required")
		}
		return nil
	case "gcp":
		if account.GetProjectID() == "" {
			return fmt.Errorf("GCP project_id is required")
		}
		return nil
	case "tencent":
		if account.GetTencentAppID() == "" {
			return fmt.Errorf("Tencent app_id is required")
		}
		return nil
	case "aws":
		if account.GetAccountID() == "" {
			return fmt.Errorf("AWS account_id is required")
		}
		return nil
	case "azure":
		if account.GetSubscriptionID() == "" {
			return fmt.Errorf("Azure subscription_id is required")
		}
		if account.GetTenantID() == "" {
			return fmt.Errorf("Azure tenant_id is required")
		}
		return nil
	case "ibm", "ncp", "nhn", "kt", "openstack":
		// TODO: 각 CSP 타입별 필수 필드 검증은 이후 PR에서 순차적으로 추가 예정.
		// 지금은 no-op으로 통과시킨다 (이번 PR 범위는 Alibaba, GCP, Tencent, AWS, Azure만).
		return nil
	default:
		return fmt.Errorf("unsupported CSP type: %s", account.CspType)
	}
}

// validateCspRole CspRole 단위로 CSP 인프라 검증
func (s *CspAccountService) validateCspRole(ctx context.Context, role *model.CspRole) model.CspAccountValidationResult {
	result := model.CspAccountValidationResult{
		CspRoleID:   role.ID,
		CspRoleName: role.Name,
		CspType:     role.CspType,
	}

	if role.CspIdpConfig == nil {
		result.AuthMethod = "UNKNOWN"
		result.Valid = false
		result.Error = "CspIdpConfig not linked to this CspRole"
		return result
	}

	result.AuthMethod = string(role.CspIdpConfig.AuthMethod)

	valCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	switch role.CspType {
	case "aws":
		s.validateAWSRole(valCtx, role, &result)
	default:
		s.validateGenericRole(valCtx, role, &result)
	}

	return result
}

// validateAWSRole AWS CspRole 검증 (OIDC/SAML: IDP+RoleTrust, SECRET_KEY: CallerIdentity)
func (s *CspAccountService) validateAWSRole(ctx context.Context, role *model.CspRole, result *model.CspAccountValidationResult) {
	cfg := role.CspIdpConfig

	switch cfg.AuthMethod {
	case model.AuthMethodOIDC, model.AuthMethodSAML:
		// 관리용 자격증명으로 provider 와 신뢰 정책을 확인한다 (IAM-TECH-045 M2, 진단 API 와 같은 판정).
		// 기준값은 IdP Config 이다. 저장된 idp_identifier 가 다르면 경고만 붙인다
		method := string(cfg.AuthMethod)
		verifier := s.resolveTrustVerifier()
		detail, err := verifier.VerifyTargetProvider(ctx, role, method)
		if err != nil {
			result.Valid = false
			result.Error = fmt.Sprintf("%s provider check failed: %v", method, err)
			return
		}
		trust := verifier.VerifyTargetTrustPolicy(ctx, role, method)
		result.TrustPolicy = trust
		trustDetail, err := trustStepResult(trust)
		if err != nil {
			result.Valid = false
			result.Error = fmt.Sprintf("Role trust check failed: %v", err)
			return
		}
		result.Valid = true
		result.Detail = detail + " | " + trustDetail

	case model.AuthMethodSecretKey:
		accessKeyID := cfg.GetAccessKeyID()
		secretKey := cfg.GetSecretAccessKey()
		if accessKeyID == "" || secretKey == "" {
			result.Valid = false
			result.Error = "access_key_id or secret_access_key is empty in CspIdpConfig"
			return
		}
		// region: 계정 account_info.region, 없으면 기본 리전 (IAM-BUG-065)
		region := awsCallRegion("")
		if reg, rerr := ResolveCspRegion("aws", "", cspRoleAccount(role)); rerr == nil {
			region = reg.CallRegion
		}
		detail, err := s.awsCredService.CheckCallerIdentity(ctx, accessKeyID, secretKey, region)
		if err != nil {
			result.Valid = false
			result.Error = fmt.Sprintf("CallerIdentity check failed: %v", err)
			return
		}
		result.Valid = true
		result.Detail = detail

	default:
		result.Valid = false
		result.Error = fmt.Sprintf("unsupported auth method for AWS: %s", cfg.AuthMethod)
	}
}

// validateGenericRole GCP/Azure 등 — config 필수 필드 존재 확인 (인프라 레벨 체크 미구현)
func (s *CspAccountService) validateGenericRole(ctx context.Context, role *model.CspRole, result *model.CspAccountValidationResult) {
	cfg := role.CspIdpConfig
	if cfg.AuthMethod == model.AuthMethodSecretKey {
		if cfg.GetAccessKeyID() == "" || cfg.GetSecretAccessKey() == "" {
			result.Valid = false
			result.Error = "access_key_id or secret_access_key is empty in CspIdpConfig"
			return
		}
		result.Valid = true
		result.Detail = "SECRET_KEY config fields present (live validation not implemented for this CSP)"
		return
	}
	// OIDC/SAML: IdpIdentifier + IamIdentifier 존재 확인
	if role.IdpIdentifier == "" {
		result.Valid = false
		result.Error = "IdpIdentifier is empty"
		return
	}
	result.Valid = true
	result.Detail = fmt.Sprintf("%s config fields present (live infrastructure check not implemented for %s)", cfg.AuthMethod, role.CspType)
}

// GetActiveCspAccounts 활성 CSP 계정 목록 조회
func (s *CspAccountService) GetActiveCspAccounts() ([]*model.CspAccount, error) {
	accounts, err := s.cspAccountRepo.GetActiveAccounts()
	if err != nil {
		return nil, fmt.Errorf("failed to get active CSP accounts: %w", err)
	}
	return accounts, nil
}

// GetCspAccountsByCspType CSP 타입별 계정 목록 조회
func (s *CspAccountService) GetCspAccountsByCspType(cspType string) ([]*model.CspAccount, error) {
	accounts, err := s.cspAccountRepo.GetByCspType(cspType)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP accounts by type: %w", err)
	}
	return accounts, nil
}

// ActivateCspAccount CSP 계정 활성화
func (s *CspAccountService) ActivateCspAccount(id uint) error {
	account, err := s.cspAccountRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("CSP account not found with ID: %d", id)
	}

	account.IsActive = true
	if err := s.cspAccountRepo.Update(account); err != nil {
		return fmt.Errorf("failed to activate CSP account: %w", err)
	}

	log.Printf("Activated CSP account: %s (ID: %d)", account.Name, account.ID)
	return nil
}

// DeactivateCspAccount CSP 계정 비활성화
func (s *CspAccountService) DeactivateCspAccount(id uint) error {
	account, err := s.cspAccountRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("CSP account not found with ID: %d", id)
	}

	account.IsActive = false
	if err := s.cspAccountRepo.Update(account); err != nil {
		return fmt.Errorf("failed to deactivate CSP account: %w", err)
	}

	log.Printf("Deactivated CSP account: %s (ID: %d)", account.Name, account.ID)
	return nil
}

// validateAccountRegion 계정 account_info.region 검증: 값이 있으면 형식만 본다
// (비어 있으면 발급 때 CSP 기본 리전을 쓰므로 필수가 아니다)
func validateAccountRegion(info map[string]string) error {
	region := strings.TrimSpace(info["region"])
	if region == "" {
		return nil
	}
	return ValidateRegionFormat(region)
}
