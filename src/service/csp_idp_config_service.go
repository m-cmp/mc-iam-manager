package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"gorm.io/gorm"
)

// CspIdpConfigService CSP IDP 설정 서비스
type CspIdpConfigService struct {
	db               *gorm.DB
	cspIdpConfigRepo *repository.CspIdpConfigRepository
	cspAccountRepo   *repository.CspAccountRepository
	keycloakService  KeycloakService
	// 관리용 SAML 인증에서 테스트가 바꿔 끼울 때만 쓴다 (nil 이면 실제 Keycloak·STS)
	samlIssuer samlAssertionIssuer
	samlSts    samlStsCaller
	// pairSyncer Config 저장 뒤 사용자용 Role 쌍 맞추기 (nil 이면 SamlPairService)
	pairSyncer configPairSyncer
}

// NewCspIdpConfigService 새 CspIdpConfigService 인스턴스 생성
func NewCspIdpConfigService(db *gorm.DB, keycloakService KeycloakService) *CspIdpConfigService {
	return &CspIdpConfigService{
		db:               db,
		cspIdpConfigRepo: repository.NewCspIdpConfigRepository(db),
		cspAccountRepo:   repository.NewCspAccountRepository(db),
		keycloakService:  keycloakService,
	}
}

// CreateCspIdpConfig CSP IDP 설정 생성
func (s *CspIdpConfigService) CreateCspIdpConfig(req *model.CreateCspIdpConfigRequest) (*model.CspIdpConfig, error) {
	// CSP 계정 존재 확인
	account, err := s.cspAccountRepo.GetByID(req.CspAccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("CSP account not found with ID: %d", req.CspAccountID)
	}

	// 이름 중복 확인
	exists, err := s.cspIdpConfigRepo.ExistsByNameAndAccountID(req.Name, req.CspAccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to check IDP config existence: %w", err)
	}
	if exists {
		return nil, fmt.Errorf("IDP config with name '%s' already exists for this account", req.Name)
	}

	// IDP 설정 생성
	idpConfig := &model.CspIdpConfig{
		Name:         req.Name,
		CspAccountID: req.CspAccountID,
		AuthMethod:   req.AuthMethod,
		Config:       req.Config,
		IsActive:     true,
		Description:  req.Description,
	}

	idpConfig.CspAccount = account
	if err := validateSecretKeyConfigForSave(idpConfig); err != nil {
		return nil, err
	}
	if err := s.validateSamlClients(idpConfig); err != nil {
		return nil, err
	}
	idpConfig.CspAccount = nil // 연관 저장·응답은 기존과 같게 둔다

	if err := s.cspIdpConfigRepo.Create(idpConfig); err != nil {
		return nil, fmt.Errorf("failed to create IDP config: %w", err)
	}

	log.Printf("Created CSP IDP config: %s (method: %s)", idpConfig.Name, idpConfig.AuthMethod)
	return idpConfig, nil
}

// GetCspIdpConfigByID ID로 CSP IDP 설정 조회
func (s *CspIdpConfigService) GetCspIdpConfigByID(id uint) (*model.CspIdpConfig, error) {
	idpConfig, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return nil, fmt.Errorf("IDP config not found with ID: %d", id)
	}
	return idpConfig, nil
}

// ListCspIdpConfigs CSP IDP 설정 목록 조회
func (s *CspIdpConfigService) ListCspIdpConfigs(filter *model.CspIdpConfigFilter) ([]*model.CspIdpConfig, error) {
	configs, err := s.cspIdpConfigRepo.List(filter)
	if err != nil {
		return nil, fmt.Errorf("failed to list IDP configs: %w", err)
	}
	return configs, nil
}

// UpdateCspIdpConfig CSP IDP 설정 수정
func (s *CspIdpConfigService) UpdateCspIdpConfig(id uint, req *model.UpdateCspIdpConfigRequest) (*model.CspIdpConfig, error) {
	// 기존 설정 조회
	idpConfig, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return nil, fmt.Errorf("IDP config not found with ID: %d", id)
	}

	// 필드 업데이트
	if req.Name != "" {
		// 이름 변경 시 중복 확인
		if req.Name != idpConfig.Name {
			exists, err := s.cspIdpConfigRepo.ExistsByNameAndAccountID(req.Name, idpConfig.CspAccountID)
			if err != nil {
				return nil, fmt.Errorf("failed to check IDP config existence: %w", err)
			}
			if exists {
				return nil, fmt.Errorf("IDP config with name '%s' already exists", req.Name)
			}
		}
		idpConfig.Name = req.Name
	}
	if req.Config != nil {
		idpConfig.Config = req.Config
	}
	if req.IsActive != nil {
		idpConfig.IsActive = *req.IsActive
	}
	if req.Description != "" {
		idpConfig.Description = req.Description
	}

	// config 는 통째로 바뀌므로 병합한 결과가 아니라 저장할 값 전체를 확인한다
	if req.Config != nil {
		if err := validateSecretKeyConfigForSave(idpConfig); err != nil {
			return nil, err
		}
		if err := s.validateSamlClients(idpConfig); err != nil {
			return nil, err
		}
	}

	if err := s.cspIdpConfigRepo.Update(idpConfig); err != nil {
		return nil, fmt.Errorf("failed to update IDP config: %w", err)
	}

	log.Printf("Updated CSP IDP config: %s (ID: %d)", idpConfig.Name, idpConfig.ID)
	return idpConfig, nil
}

// configPairSyncer IdP Config 저장 뒤 사용자용 Role 쌍 맞추기 (IAM-TECH-058). 테스트는 Keycloak 을 가짜로 바꾼 SamlPairService
type configPairSyncer interface {
	SyncAfterConfigSave(before *model.CspIdpConfig, configID uint) *model.SamlPairConfigSync
}

func (s *CspIdpConfigService) configPairs() configPairSyncer {
	if s.pairSyncer == nil {
		s.pairSyncer = NewSamlPairService(s.db)
	}
	return s.pairSyncer
}

// CreateCspIdpConfigAndSyncPairs Config 를 만든 뒤, 서비스 계정 방식 aws SAML Config 이면 그 Config 의 쌍을 맞춘다.
// 저장 전 검증에서 거절되면 Keycloak 을 부르지 않는다. 쌍 결과가 없으면(대상 아님) nil 이다
func (s *CspIdpConfigService) CreateCspIdpConfigAndSyncPairs(req *model.CreateCspIdpConfigRequest) (*model.CspIdpConfig, *model.SamlPairConfigSync, error) {
	cfg, err := s.CreateCspIdpConfig(req)
	if err != nil {
		return nil, nil, err
	}
	return cfg, s.configPairs().SyncAfterConfigSave(nil, cfg.ID), nil
}

// UpdateCspIdpConfigAndSyncPairs Config 를 고친 뒤, 서비스 계정 방식 대상이 되었거나 사용자용 클라이언트가 바뀌었으면 그 Config 의 쌍을 맞춘다
func (s *CspIdpConfigService) UpdateCspIdpConfigAndSyncPairs(id uint, req *model.UpdateCspIdpConfigRequest) (*model.CspIdpConfig, *model.SamlPairConfigSync, error) {
	before, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get IDP config: %w", err)
	}
	if before != nil {
		copied := *before
		copied.Config = make(map[string]string, len(before.Config))
		for k, v := range before.Config {
			copied.Config[k] = v
		}
		before = &copied
	}
	cfg, err := s.UpdateCspIdpConfig(id, req)
	if err != nil {
		return nil, nil, err
	}
	return cfg, s.configPairs().SyncAfterConfigSave(before, cfg.ID), nil
}

// DeleteCspIdpConfig CSP IDP 설정 삭제
func (s *CspIdpConfigService) DeleteCspIdpConfig(id uint) error {
	// 설정 존재 확인
	exists, err := s.cspIdpConfigRepo.ExistsByID(id)
	if err != nil {
		return fmt.Errorf("failed to check IDP config existence: %w", err)
	}
	if !exists {
		return fmt.Errorf("IDP config not found with ID: %d", id)
	}

	// TODO: 연관된 CspRole 확인 (CspRole.CspIdpConfigID 참조)

	if err := s.cspIdpConfigRepo.Delete(id); err != nil {
		return fmt.Errorf("failed to delete IDP config: %w", err)
	}

	log.Printf("Deleted CSP IDP config with ID: %d", id)
	return nil
}

// TestConnection IDP 연결 테스트
func (s *CspIdpConfigService) TestConnection(ctx context.Context, id uint) error {
	idpConfig, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return fmt.Errorf("IDP config not found with ID: %d", id)
	}

	// CSP 계정 정보 조회
	account, err := s.cspAccountRepo.GetByID(idpConfig.CspAccountID)
	if err != nil {
		return fmt.Errorf("failed to get CSP account: %w", err)
	}

	// 인증 방식에 따른 연결 테스트
	switch idpConfig.AuthMethod {
	case model.AuthMethodOIDC:
		return s.testOidcConnection(ctx, idpConfig, account)
	case model.AuthMethodSAML:
		return s.testSamlConnection(ctx, idpConfig, account)
	case model.AuthMethodSecretKey:
		return s.testSecretKeyConnection(ctx, idpConfig, account)
	default:
		return fmt.Errorf("unsupported auth method: %s", idpConfig.AuthMethod)
	}
}

// testOidcConnection OIDC 연결 테스트
func (s *CspIdpConfigService) testOidcConnection(ctx context.Context, idpConfig *model.CspIdpConfig, account *model.CspAccount) error {
	switch account.CspType {
	case "aws":
		return s.testAwsOidcConnection(ctx, idpConfig, account)
	case "gcp":
		// TODO: GCP Workload Identity Federation 테스트
		return fmt.Errorf("GCP OIDC connection test not implemented yet")
	case "azure":
		// TODO: Azure AD Workload Identity 테스트
		return fmt.Errorf("Azure OIDC connection test not implemented yet")
	default:
		return fmt.Errorf("unsupported CSP type: %s", account.CspType)
	}
}

// testAwsOidcConnection AWS OIDC 연결 테스트
func (s *CspIdpConfigService) testAwsOidcConnection(ctx context.Context, idpConfig *model.CspIdpConfig, account *model.CspAccount) error {
	// Role ARN 은 IdP Config 의 role_arn 만 쓴다. .env 는 최초 설정(부트스트랩이 Config 에 저장)에만 쓰고,
	// 실행 중에는 DB 값만 읽는다 — env(MC_IAM_MANAGER_AWS_IDENTITY_ROLE_ARN)로 대체하면 Config 값이 비어도 테스트가 성공해 설정 누락이 가려진다
	roleArn := ""
	if idpConfig.Config != nil {
		roleArn = idpConfig.Config["role_arn"]
	}
	if roleArn == "" {
		return fmt.Errorf("role_arn is not configured")
	}

	// Keycloak에서 OIDC 토큰 획득
	token, err := s.keycloakService.GetClientCredentialsToken(ctx)
	if err != nil {
		return fmt.Errorf("failed to get Keycloak token: %w", err)
	}

	// AWS STS 클라이언트 생성
	// region: 계정 account_info.region, 없으면 기본 리전 (발급과 같은 ResolveCspRegion, IAM-BUG-065)
	region := awsCallRegion("")
	if reg, rerr := ResolveCspRegion("aws", "", account); rerr == nil {
		region = reg.CallRegion
	}

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return fmt.Errorf("failed to load AWS config: %w", err)
	}

	stsClient := sts.NewFromConfig(cfg)

	// AssumeRoleWithWebIdentity 테스트
	input := &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          aws.String(roleArn),
		RoleSessionName:  aws.String("mciam-connection-test"),
		WebIdentityToken: aws.String(token.AccessToken),
		DurationSeconds:  aws.Int32(900), // 최소 15분
	}

	result, err := stsClient.AssumeRoleWithWebIdentity(ctx, input)
	if err != nil {
		return fmt.Errorf("AWS OIDC connection test failed: %w", err)
	}

	log.Printf("AWS OIDC connection test successful. AssumedRoleUser: %s", *result.AssumedRoleUser.Arn)
	return nil
}

// testSamlConnection SAML 연결 테스트
func (s *CspIdpConfigService) testSamlConnection(ctx context.Context, idpConfig *model.CspIdpConfig, account *model.CspAccount) error {
	if account == nil || account.CspType != "aws" {
		return fmt.Errorf("SAML connection test not implemented yet")
	}
	if missing := missingManagementSamlKeys(idpConfig); len(missing) > 0 {
		return fmt.Errorf("SAML connection test needs %s", strings.Join(missing, ", "))
	}
	region := awsCallRegion("")
	if reg, rerr := ResolveCspRegion("aws", "", account); rerr == nil {
		region = reg.CallRegion
	}
	if _, err := s.assumeManagementRoleWithSaml(ctx, idpConfig, idpConfig.Config["role_arn"], 900, region); err != nil {
		return fmt.Errorf("AWS SAML connection test failed: %w", err)
	}
	log.Printf("AWS SAML connection test successful (IdP config %d)", idpConfig.ID)
	return nil
}

// testSecretKeyConnection Secret Key 연결 테스트
func (s *CspIdpConfigService) testSecretKeyConnection(ctx context.Context, idpConfig *model.CspIdpConfig, account *model.CspAccount) error {
	switch account.CspType {
	case "aws":
		return s.testAwsSecretKeyConnection(ctx, idpConfig, account)
	case "gcp":
		// TODO: GCP 서비스 계정 키 테스트
		return fmt.Errorf("GCP Secret Key connection test not implemented yet")
	case "azure":
		// TODO: Azure 서비스 프린시펄 테스트
		return fmt.Errorf("Azure Secret Key connection test not implemented yet")
	default:
		return fmt.Errorf("unsupported CSP type: %s", account.CspType)
	}
}

// testAwsSecretKeyConnection AWS Secret Key 연결 테스트
func (s *CspIdpConfigService) testAwsSecretKeyConnection(ctx context.Context, idpConfig *model.CspIdpConfig, account *model.CspAccount) error {
	accessKeyID := idpConfig.GetAccessKeyID()
	secretAccessKey := idpConfig.GetSecretAccessKey()

	if accessKeyID == "" || secretAccessKey == "" {
		return fmt.Errorf("access_key_id or secret_access_key is not configured")
	}

	// 암호화된 경우 복호화 필요
	if idpConfig.IsEncrypted() {
		// TODO: 복호화 로직 구현
		return fmt.Errorf("encrypted secret key decryption not implemented yet")
	}

	// AWS 설정 생성
	// region: 계정 account_info.region, 없으면 기본 리전 (발급과 같은 ResolveCspRegion, IAM-BUG-065)
	region := awsCallRegion("")
	if reg, rerr := ResolveCspRegion("aws", "", account); rerr == nil {
		region = reg.CallRegion
	}

	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			accessKeyID,
			secretAccessKey,
			"",
		)),
	)
	if err != nil {
		return fmt.Errorf("failed to load AWS config: %w", err)
	}

	// STS GetCallerIdentity로 자격 증명 테스트
	stsClient := sts.NewFromConfig(cfg)
	result, err := stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return fmt.Errorf("AWS Secret Key connection test failed: %w", err)
	}

	log.Printf("AWS Secret Key connection test successful. Account: %s, Arn: %s", *result.Account, *result.Arn)
	return nil
}

// GetIdpConfigsByAuthMethod 인증 방식별 IDP 설정 목록 조회
func (s *CspIdpConfigService) GetIdpConfigsByAuthMethod(authMethod model.AuthMethodType) ([]*model.CspIdpConfig, error) {
	configs, err := s.cspIdpConfigRepo.GetByAuthMethod(authMethod)
	if err != nil {
		return nil, fmt.Errorf("failed to get IDP configs by auth method: %w", err)
	}
	return configs, nil
}

// ActivateIdpConfig IDP 설정 활성화
func (s *CspIdpConfigService) ActivateIdpConfig(id uint) error {
	idpConfig, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return fmt.Errorf("IDP config not found with ID: %d", id)
	}

	idpConfig.IsActive = true
	if err := s.cspIdpConfigRepo.Update(idpConfig); err != nil {
		return fmt.Errorf("failed to activate IDP config: %w", err)
	}

	log.Printf("Activated CSP IDP config: %s (ID: %d)", idpConfig.Name, idpConfig.ID)
	return nil
}

// DeactivateIdpConfig IDP 설정 비활성화
func (s *CspIdpConfigService) DeactivateIdpConfig(id uint) error {
	idpConfig, err := s.cspIdpConfigRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return fmt.Errorf("IDP config not found with ID: %d", id)
	}

	idpConfig.IsActive = false
	if err := s.cspIdpConfigRepo.Update(idpConfig); err != nil {
		return fmt.Errorf("failed to deactivate IDP config: %w", err)
	}

	log.Printf("Deactivated CSP IDP config: %s (ID: %d)", idpConfig.Name, idpConfig.ID)
	return nil
}

// AssumeRoleWithIdpConfig IDP 설정을 사용하여 임시 자격 증명 획득
func (s *CspIdpConfigService) AssumeRoleWithIdpConfig(ctx context.Context, idpConfigID uint, roleArn string, sessionName string, durationSeconds int32) (*model.TempCredential, error) {
	idpConfig, err := s.cspIdpConfigRepo.GetByID(idpConfigID)
	if err != nil {
		return nil, fmt.Errorf("failed to get IDP config: %w", err)
	}
	if idpConfig == nil {
		return nil, fmt.Errorf("IDP config not found with ID: %d", idpConfigID)
	}

	if !idpConfig.IsActive {
		return nil, fmt.Errorf("IDP config is not active")
	}

	account, err := s.cspAccountRepo.GetByID(idpConfig.CspAccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP account: %w", err)
	}

	if account.CspType != "aws" {
		return nil, fmt.Errorf("only AWS is supported for AssumeRole currently")
	}

	// region: 계정 account_info.region, 없으면 기본 리전 (발급과 같은 ResolveCspRegion, IAM-BUG-065)
	region := awsCallRegion("")
	if reg, rerr := ResolveCspRegion("aws", "", account); rerr == nil {
		region = reg.CallRegion
	}

	switch idpConfig.AuthMethod {
	case model.AuthMethodOIDC:
		return s.assumeRoleWithOidc(ctx, idpConfig, roleArn, sessionName, durationSeconds, region)
	case model.AuthMethodSAML:
		if durationSeconds < 900 {
			durationSeconds = 3600 // 기본 1시간
		}
		return s.assumeManagementRoleWithSaml(ctx, idpConfig, roleArn, durationSeconds, region)
	case model.AuthMethodSecretKey:
		return s.assumeRoleWithSecretKey(ctx, idpConfig, roleArn, sessionName, durationSeconds, region)
	default:
		return nil, fmt.Errorf("unsupported auth method for AssumeRole: %s", idpConfig.AuthMethod)
	}
}

// assumeRoleWithOidc OIDC를 사용하여 역할 인수
func (s *CspIdpConfigService) assumeRoleWithOidc(ctx context.Context, idpConfig *model.CspIdpConfig, roleArn string, sessionName string, durationSeconds int32, region string) (*model.TempCredential, error) {
	// Keycloak에서 OIDC 토큰 획득
	token, err := s.keycloakService.GetClientCredentialsToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get Keycloak token: %w", err)
	}

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	stsClient := sts.NewFromConfig(cfg)

	if durationSeconds < 900 {
		durationSeconds = 3600 // 기본 1시간
	}

	input := &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          aws.String(roleArn),
		RoleSessionName:  aws.String(sessionName),
		WebIdentityToken: aws.String(token.AccessToken),
		DurationSeconds:  aws.Int32(durationSeconds),
	}

	result, err := stsClient.AssumeRoleWithWebIdentity(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("failed to assume role with OIDC: %w", err)
	}

	return &model.TempCredential{
		Provider:        "aws",
		AuthType:        "oidc",
		AccessKeyId:     *result.Credentials.AccessKeyId,
		SecretAccessKey: *result.Credentials.SecretAccessKey,
		SessionToken:    *result.Credentials.SessionToken,
		Region:          region,
		IssuedAt:        time.Now(),
		ExpiresAt:       *result.Credentials.Expiration,
		IsActive:        true,
	}, nil
}

// assumeRoleWithSecretKey Secret Key를 사용하여 역할 인수
func (s *CspIdpConfigService) assumeRoleWithSecretKey(ctx context.Context, idpConfig *model.CspIdpConfig, roleArn string, sessionName string, durationSeconds int32, region string) (*model.TempCredential, error) {
	accessKeyID := idpConfig.GetAccessKeyID()
	secretAccessKey := idpConfig.GetSecretAccessKey()

	if accessKeyID == "" || secretAccessKey == "" {
		return nil, fmt.Errorf("access_key_id or secret_access_key is not configured")
	}

	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			accessKeyID,
			secretAccessKey,
			"",
		)),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	stsClient := sts.NewFromConfig(cfg)

	if durationSeconds < 900 {
		durationSeconds = 3600 // 기본 1시간
	}

	input := &sts.AssumeRoleInput{
		RoleArn:         aws.String(roleArn),
		RoleSessionName: aws.String(sessionName),
		DurationSeconds: aws.Int32(durationSeconds),
	}

	result, err := stsClient.AssumeRole(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("failed to assume role with secret key: %w", err)
	}

	return &model.TempCredential{
		Provider:        "aws",
		AuthType:        "secret_key",
		AccessKeyId:     *result.Credentials.AccessKeyId,
		SecretAccessKey: *result.Credentials.SecretAccessKey,
		SessionToken:    *result.Credentials.SessionToken,
		Region:          region,
		IssuedAt:        time.Now(),
		ExpiresAt:       *result.Credentials.Expiration,
		IsActive:        true,
	}, nil
}

// GetIdpSummary CSP 계정별 IDP 설정 현황 요약 조회
func (s *CspIdpConfigService) GetIdpSummary() ([]model.CspIdpSummary, error) {
	rows, err := s.cspIdpConfigRepo.GetSummary()
	if err != nil {
		return nil, fmt.Errorf("failed to get IDP summary: %w", err)
	}

	summaries := make([]model.CspIdpSummary, len(rows))
	for i, row := range rows {
		summaries[i] = model.CspIdpSummary{
			CspAccountID:   row.CspAccountID,
			CspAccountName: row.CspAccountName,
			CspType:        row.CspType,
			TotalCount:     row.TotalCount,
			ActiveCount:    row.ActiveCount,
			MethodCounts: map[string]int{
				"OIDC":       row.OidcCount,
				"SAML":       row.SamlCount,
				"SECRET_KEY": row.SecretKeyCount,
			},
		}
	}
	return summaries, nil
}

// BulkHealthCheck 활성 IDP 설정 전체 연결 상태 일괄 확인
func (s *CspIdpConfigService) BulkHealthCheck(filter *model.BulkHealthCheckRequest) (*model.BulkHealthCheckResponse, error) {
	isActive := true
	listFilter := &model.CspIdpConfigFilter{IsActive: &isActive}
	if filter != nil && filter.CspAccountID != nil {
		listFilter.CspAccountID = filter.CspAccountID
	}

	configs, err := s.cspIdpConfigRepo.List(listFilter)
	if err != nil {
		return nil, fmt.Errorf("failed to list active IDP configs: %w", err)
	}

	results := make([]model.HealthCheckResult, len(configs))
	var wg sync.WaitGroup

	for i, cfg := range configs {
		wg.Add(1)
		go func(i int, cfg *model.CspIdpConfig) {
			defer wg.Done()

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			checkedAt := time.Now().UTC().Format(time.RFC3339)
			cspType := ""
			if cfg.CspAccount != nil {
				cspType = cfg.CspAccount.CspType
			}

			err := s.TestConnection(ctx, cfg.ID)
			if err != nil {
				status := "FAILED"
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					status = "TIMEOUT"
				}
				results[i] = model.HealthCheckResult{
					ConfigID:   cfg.ID,
					ConfigName: cfg.Name,
					CspType:    cspType,
					AuthMethod: string(cfg.AuthMethod),
					Status:     status,
					ErrorMsg:   err.Error(),
					CheckedAt:  checkedAt,
				}
				return
			}

			results[i] = model.HealthCheckResult{
				ConfigID:   cfg.ID,
				ConfigName: cfg.Name,
				CspType:    cspType,
				AuthMethod: string(cfg.AuthMethod),
				Status:     "CONNECTED",
				CheckedAt:  checkedAt,
			}
		}(i, cfg)
	}
	wg.Wait()

	connectedCount := 0
	failedCount := 0
	for _, r := range results {
		if r.Status == "CONNECTED" {
			connectedCount++
		} else {
			failedCount++
		}
	}

	return &model.BulkHealthCheckResponse{
		TotalCount:     len(configs),
		ConnectedCount: connectedCount,
		FailedCount:    failedCount,
		Results:        results,
	}, nil
}

// validateSecretKeyConfigForSave SECRET_KEY Config 저장 전에 저장을 막은 CSP 인지, CSP 별 필수 키가 있는지 확인한다
// (발급·readiness 와 같은 정의, 400)
func validateSecretKeyConfigForSave(cfg *model.CspIdpConfig) error {
	if cfg == nil || cfg.AuthMethod != model.AuthMethodSecretKey || cfg.CspAccount == nil {
		return nil
	}
	if reason := secretKeySaveBlocked(cfg.CspAccount.CspType); reason != "" {
		return idpConfigRequestErrorf("%s", reason)
	}
	if err := validateSecretKeyConfig(cfg.CspAccount.CspType, cfg.Config); err != nil {
		return idpConfigRequestErrorf("%s", strings.TrimPrefix(err.Error(), ErrSecretKeyConfigInvalid.Error()+": "))
	}
	return nil
}
