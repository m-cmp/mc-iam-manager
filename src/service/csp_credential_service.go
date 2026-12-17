package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"github.com/m-cmp/mc-iam-manager/util"
	"gorm.io/gorm"
)

// credUserRepo 테스트 주입을 위한 UserRepository 인터페이스
type credUserRepo interface {
	FindEffectiveUserRoleInWorkspace(userID, workspaceID uint) (*model.EffectiveWorkspaceRole, error)
}

// credMappingRepo 테스트 주입을 위한 CspMappingRepository 인터페이스
type credMappingRepo interface {
	FindCspRoleMappingsByRoleIDAndCspType(roleID uint, cspType string, authMethod string) (*model.RoleMasterCspRoleMapping, error)
}

var (
	ErrUserNotFound            = errors.New("user not found")
	ErrWorkspaceNotFound       = errors.New("workspace not found")
	ErrNoWorkspaceRoleAssigned = errors.New("user has no role assigned in the specified workspace")
	ErrNoCspRoleMappingFound   = errors.New("no suitable CSP role mapping found for the user's roles in this workspace")
	ErrUnsupportedCspType      = errors.New("unsupported CSP type requested")
	ErrUnsupportedAuthMethod   = errors.New("unsupported auth method for this CSP type")
)

// CspCredentialService CSP 임시 자격 증명 발급 조율 서비스
type CspCredentialService struct {
	db                  *gorm.DB
	userRepo            *repository.UserRepository       // 프로덕션 용
	mappingRepo         *repository.CspMappingRepository // 프로덕션 용
	userRepoIface       credUserRepo                     // 테스트 주입용 (nil이면 userRepo 사용)
	mappingRepoIface    credMappingRepo                  // 테스트 주입용 (nil이면 mappingRepo 사용)
	awsCredService      AwsCredentialService
	gcpCredService      GcpCredentialService
	alibabaCredService  AlibabaCredentialService
	azureCredService    AzureCredentialService
	tencentCredService  TencentCredentialService
	ibmCredService      IbmCredentialService
	keycloakService     KeycloakService
	// trustVerifier SAML provider 사전 확인 (관리용 자격증명, IAM-TECH-045 M2). nil 이면 CspRoleService
	trustVerifier valTrustVerifier
	// samlIssuer AWS 서비스 계정 방식 발급의 교환 (IAM-TECH-058). nil 이면 Keycloak
	samlIssuer samlAssertionIssuer
	// issuePairLookup 서비스 계정 방식 발급 전 Role 쌍 기록 확인. nil 이면 DB
	issuePairLookup samlIssuePairLookup
}

func (s *CspCredentialService) pairLookup() samlIssuePairLookup {
	if s.issuePairLookup != nil {
		return s.issuePairLookup
	}
	return dbIssuePairLookup(s.db)
}

// NewCspCredentialService 새 CspCredentialService 인스턴스 생성
func NewCspCredentialService(db *gorm.DB) *CspCredentialService {
	userRepo := repository.NewUserRepository(db)
	mappingRepo := repository.NewCspMappingRepository(db)
	awsCredService := NewAwsCredentialService()
	gcpCredService := NewGcpCredentialService()
	alibabaCredService := NewAlibabaCredentialService()
	azureCredService := NewAzureCredentialService()
	tencentCredService := NewTencentCredentialService()
	ibmCredService := NewIbmCredentialService()
	keycloakService := NewKeycloakService()
	return &CspCredentialService{
		db:                 db,
		userRepo:           userRepo,
		mappingRepo:        mappingRepo,
		awsCredService:     awsCredService,
		gcpCredService:     gcpCredService,
		alibabaCredService: alibabaCredService,
		azureCredService:   azureCredService,
		tencentCredService: tencentCredService,
		ibmCredService:     ibmCredService,
		keycloakService:    keycloakService,
	}
}

// resolveUserRepo 테스트 주입 우선, 없으면 프로덕션 repo 반환
func (s *CspCredentialService) resolveUserRepo() credUserRepo {
	if s.userRepoIface != nil {
		return s.userRepoIface
	}
	return s.userRepo
}

// resolveMappingRepo 테스트 주입 우선, 없으면 프로덕션 repo 반환
func (s *CspCredentialService) resolveMappingRepo() credMappingRepo {
	if s.mappingRepoIface != nil {
		return s.mappingRepoIface
	}
	return s.mappingRepo
}

// GetTemporaryCredentials 사용자의 워크스페이스 역할에 기반하여 CSP 임시 자격 증명 발급
func (s *CspCredentialService) GetTemporaryCredentials(ctx context.Context, userID uint, kcUserId string, req *model.CspCredentialRequest) (resp *model.CspCredentialResponse, err error) {
	// 발급에 사용한 역할을 응답에 싣는다 (아래 1단계에서 결정)
	var usedRole *model.EffectiveWorkspaceRole
	// 발급에 사용한 region 과 출처를 응답에 싣는다 (IAM-BUG-065, 대상 CspRole 확인 후 결정)
	var usedRegion *CspRegion
	defer func() {
		if resp != nil && usedRole != nil {
			resp.UsedRole = usedRole.ToUsedRole()
		}
		if resp != nil && usedRegion != nil {
			resp.Region = usedRegion.Region
			resp.RegionSource = usedRegion.Source
			if usedRegion.Warning != "" {
				resp.Warnings = append(resp.Warnings, usedRegion.Warning)
			}
		}
	}()
	log.Printf("[CSP_CREDENTIAL] Starting GetTemporaryCredentials - UserID: %d, WorkspaceID: %s, CspType: %s", userID, req.WorkspaceID, req.CspType)

	workspaceIDInt, err := util.StringToUint(req.WorkspaceID)
	if err != nil {
		log.Printf("[CSP_CREDENTIAL] Error converting workspace ID: %v", err)
		return nil, fmt.Errorf("invalid workspace ID: %w", err)
	}
	if workspaceIDInt == 0 {
		log.Printf("[CSP_CREDENTIAL] Error: workspace ID is 0")
		return nil, fmt.Errorf("workspace ID is required")
	}

	cspType := req.CspType
	if cspType == "" {
		log.Printf("[CSP_CREDENTIAL] Error: csp type is empty")
		return nil, fmt.Errorf("csp type is required")
	}
	log.Printf("[CSP_CREDENTIAL] Parameters - WorkspaceID: %d, CspType: %s, Region(request): %s", workspaceIDInt, cspType, req.Region)

	// 1. Get User's effective Role for the specified Workspace (직접 배정 우선, 없으면 그룹 상속 —
	// P1-3/OPEN-016 결정: 그룹 워크스페이스 역할도 실제 발급 근거로 인정한다)
	log.Printf("[CSP_CREDENTIAL] Getting user's effective role for workspace...")
	userWorkspaceRole, err := s.resolveUserRepo().FindEffectiveUserRoleInWorkspace(userID, workspaceIDInt)
	if err != nil {
		log.Printf("[CSP_CREDENTIAL] Error finding user role in workspace: %v", err)
		return nil, fmt.Errorf("failed to get user roles: %w", err)
	}

	// Check if userWorkspaceRole is nil (user has no role in this workspace, direct or group)
	if userWorkspaceRole == nil {
		log.Printf("[CSP_CREDENTIAL] Error: user has no role assigned in workspace %d", workspaceIDInt)
		return nil, ErrNoWorkspaceRoleAssigned
	}
	usedRole = userWorkspaceRole
	log.Printf("[CSP_CREDENTIAL] Found user workspace role - RoleID: %d, source: %s", userWorkspaceRole.RoleID, userWorkspaceRole.Source)

	// 2. Find the first matching CSP role mapping (authMethod 지정 시 해당 방식 매핑만 조회)
	log.Printf("[CSP_CREDENTIAL] Finding CSP role mappings for role %d, csp type %s, authMethod %s", userWorkspaceRole.RoleID, cspType, req.AuthMethod)
	targetMapping, err := s.resolveMappingRepo().FindCspRoleMappingsByRoleIDAndCspType(userWorkspaceRole.RoleID, cspType, req.AuthMethod)
	if err != nil {
		log.Printf("[CSP_CREDENTIAL] Error finding CSP role mapping for role %d: %v", userWorkspaceRole.RoleID, err)
		if errors.Is(err, repository.ErrAmbiguousCspRoleMapping) {
			return nil, err
		}
	}

	if targetMapping == nil {
		log.Printf("[CSP_CREDENTIAL] Error: No CSP role mappings found for role %d and csp type %s", userWorkspaceRole.RoleID, cspType)
		return nil, ErrNoCspRoleMappingFound
	}

	// CspRoles 배열에서 첫 번째 요소를 사용
	if len(targetMapping.CspRoles) == 0 {
		log.Printf("[CSP_CREDENTIAL] Error: No CSP roles found in mapping")
		return nil, fmt.Errorf("CSP 역할 정보가 없습니다")
	}
	targetCspRole := targetMapping.CspRoles[0]
	log.Printf("[CSP_CREDENTIAL] Found CSP role mapping - RoleID: %d, CspRoleID: %d", targetMapping.RoleID, targetCspRole.ID)

	// region: 요청 → 대상 CspRole 의 CSP 계정 account_info.region (IAM-BUG-065). 필수 CSP 인데 없으면 STS 를 부르지 않는다
	regionInfo, err := ResolveCspRegion(cspType, req.Region, cspRoleAccount(targetCspRole))
	if err != nil {
		log.Printf("[CSP_CREDENTIAL] Error resolving region: %v", err)
		return nil, err
	}
	usedRegion = &regionInfo
	region := regionInfo.CallRegion
	log.Printf("[CSP_CREDENTIAL] Region: %q (source: %s, call: %q)", regionInfo.Region, regionInfo.Source, region)

	// 3. IDP ARN 가져오기
	if targetCspRole == nil {
		log.Printf("[CSP_CREDENTIAL] Error: CSP role information is nil")
		return nil, fmt.Errorf("CSP 역할 정보가 없습니다")
	}
	idpArn := targetCspRole.IdpIdentifier
	if idpArn == "" {
		log.Printf("[CSP_CREDENTIAL] Error: IDP ARN is empty")
		return nil, fmt.Errorf("IDP ARN이 설정되지 않았습니다")
	}
	log.Printf("[CSP_CREDENTIAL] IDP ARN: %s", idpArn)

	// 4. Role ARN 가져오기
	roleArn := targetCspRole.IamIdentifier
	if roleArn == "" {
		log.Printf("[CSP_CREDENTIAL] Error: Role ARN is empty")
		return nil, fmt.Errorf("Role ARN이 설정되지 않았습니다")
	}
	log.Printf("[CSP_CREDENTIAL] Role ARN: %s", roleArn)

	// 5. Determine auth method from CspIdpConfig (with backward-compat defaults)
	authMethod := model.AuthMethodType("")
	if targetCspRole.CspIdpConfig != nil {
		authMethod = targetCspRole.CspIdpConfig.AuthMethod
	}
	if authMethod == "" {
		switch cspType {
		case "aws", "gcp", "alibaba":
			authMethod = model.AuthMethodOIDC
		}
	}
	log.Printf("[CSP_CREDENTIAL] Auth method resolved: cspType=%s, authMethod=%s", cspType, authMethod)

	// 6. Dispatch by (cspType, authMethod)
	switch cspType {
	case "aws":
		switch authMethod {
		case model.AuthMethodOIDC:
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling AWS AssumeRoleWithWebIdentity...")
			return s.awsCredService.AssumeRoleWithWebIdentity(ctx, roleArn, kcUserId, impersonationToken.AccessToken, idpArn, region)
		case model.AuthMethodSAML:
			// === 사전 체크 게이트: DB / Keycloak / CSP 설정 상태 확인 ===

			// Check 1: DB — saml_client_id (CspRole extendedConfig → 소속 Config, IAM-TECH-058)
			samlClientAudience, err := userSamlClientID(targetCspRole)
			if err != nil {
				return nil, err
			}
			log.Printf("[CSP_CREDENTIAL] Check 1 PASS: saml_client_id=%s (CspRole %d, service account=%t)", samlClientAudience, targetCspRole.ID, samlIssueByServiceAccount(targetCspRole))
			exchangeHint := "(2) token-exchange permission에서 mciam-oidc-Client policy 연결"
			if samlIssueByServiceAccount(targetCspRole) {
				// 서비스 계정 방식: 그 Role 의 쌍이 Keycloak 에 반영됐는지 기록으로 먼저 확인한다
				if err := checkIssuePairReady(targetCspRole, samlClientAudience, s.pairLookup()); err != nil {
					return nil, err
				}
				exchangeHint = "(2) POST /api/setup/keycloak-saml 로 사용자용 교환 클라이언트(" + SamlExchangeClientIssue + ")·교환 policy 확인"
			}

			// Check 2: Keycloak — SAML 클라이언트·Role mapper 확인
			if err := s.checkKeycloakSamlClient(ctx, "aws", samlClientAudience, exchangeHint); err != nil {
				return nil, err
			}

			// Check 3: CSP — AWS SAML Provider 존재 확인 (관리용 자격증명)
			//   - 발급에 쓸 provider 가 AWS 에 없으면(NoSuchEntity) 중단: AssumeRoleWithSAML 이 항상 실패한다
			//   - 권한 부족·일시 오류 등 확인 자체가 안 되면 경고만 남기고 발급을 계속한다
			verifier := s.trustVerifier
			if verifier == nil {
				verifier = NewCspRoleService(s.db, s.keycloakService)
			}
			if _, err := verifier.VerifyTargetProvider(ctx, targetCspRole, string(model.AuthMethodSAML)); err != nil {
				var pnf *ProviderNotFoundError
				if errors.As(err, &pnf) && pnf.ProviderArn == idpArn {
					return nil, fmt.Errorf("[설정 오류: CSP] %w. 조치: IdP Config(id=%s) 의 saml_provider_arn 과 CSP Role(id=%d) 의 IDP Identifier 가 "+
						"AWS IAM → Identity providers 의 SAML Provider ARN 과 같은지 확인하고, 없으면 SAML Provider 를 등록(Keycloak metadata XML 업로드)",
						err, idpConfigIDString(targetCspRole), targetCspRole.ID)
				}
				log.Printf("[CSP_CREDENTIAL] Check 3 WARN: AWS SAML Provider 확인 실패(관리용 자격증명) — idpArn=%s, err=%v. 발급은 계속한다. "+
					"미등록 시 조치: AWS IAM → Identity providers에서 SAML Provider 등록 및 Keycloak metadata XML 업로드", idpArn, err)
			} else {
				log.Printf("[CSP_CREDENTIAL] Check 3 PASS: AWS SAML Provider '%s' 확인", idpArn)
			}

			// 모든 체크 통과 — SAML Assertion 발급 및 STS 호출
			// 서비스 계정 방식이면 사용자용 교환(실패해도 password grant 로 바꾸지 않음), 아니면 password grant
			samlAssertion, err := issueAwsSamlAssertion(ctx, targetCspRole, samlClientAudience, s.keycloakService, s.samlIssuer)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting SAML assertion for AWS: %v", err)
				return nil, fmt.Errorf("SAML Assertion 발급 실패: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling AWS AssumeRoleWithSAML...")
			return s.awsCredService.AssumeRoleWithSAML(ctx, roleArn, idpArn, samlAssertion, region)
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "gcp":
		switch authMethod {
		case model.AuthMethodOIDC:
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling GCP WIF ExchangeTokenAndImpersonate (OIDC)...")
			// GCP WIF STS는 단일 문자열 aud를 요구하므로 Access Token(aud가 "account")이 아니라
			// ID Token(aud=OIDC 클라이언트 ID)을 사용해야 한다 — Alibaba OIDC(OI-1)와 동일한 이유.
			return s.gcpCredService.ExchangeTokenAndImpersonate(ctx, idpArn, roleArn, impersonationToken.IDToken, "jwt")
		case model.AuthMethodSAML:
			// 사전 체크: saml_client_id 필수(IdP 리소스명으로 대신하지 않음), Keycloak SAML 클라이언트 존재
			samlClientAudience, err := s.samlPrecheck(ctx, "gcp", targetCspRole)
			if err != nil {
				return nil, err
			}
			samlAssertion, err := s.keycloakService.GetSamlAssertionByServiceAccount(ctx, samlClientAudience)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting SAML assertion for GCP: %v", err)
				return nil, fmt.Errorf("failed to get SAML assertion for GCP: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling GCP WIF ExchangeTokenAndImpersonate (SAML)...")
			return s.gcpCredService.ExchangeTokenAndImpersonate(ctx, idpArn, roleArn, samlAssertion, "saml2")
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "alibaba":
		switch authMethod {
		case model.AuthMethodOIDC:
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token for Alibaba: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token for Alibaba: %w", err)
			}
			// Alibaba STS requires OIDC ID token (aud = single client_id), not access_token
			oidcToken := impersonationToken.IDToken
			if oidcToken == "" {
				oidcToken = impersonationToken.AccessToken
			}
			audience := ""
			if targetCspRole.CspIdpConfig != nil {
				audience = targetCspRole.CspIdpConfig.Config["audience"]
			}
			log.Printf("[CSP_CREDENTIAL] Calling Alibaba AssumeRoleWithOIDC... (audience=%s)", audience)
			return s.alibabaCredService.AssumeRoleWithOIDC(ctx, idpArn, roleArn, oidcToken, region, audience)
		case model.AuthMethodSAML:
			// === 사전 체크 게이트: DB / Keycloak / CSP 설정 상태 확인 ===
			// Check 1·2: saml_client_id 필수, Keycloak SAML 클라이언트·Role mapper
			samlClientAudience, err := s.samlPrecheck(ctx, "alibaba", targetCspRole)
			if err != nil {
				return nil, err
			}

			// Check 3: CSP — Alibaba SAML Provider 존재는 확인하지 않는다. RAM GetSAMLProvider 는 서명된(관리용 자격증명) 호출이라
			// 관리용 자격증명이 없는 이 경로에서는 부를 수 없다. provider 가 없으면 STS 가 오류를 돌려준다
			log.Printf("[CSP_CREDENTIAL] Check 3 WARN: Alibaba SAML Provider 존재는 확인하지 않음(관리용 자격증명 없이 조회할 API 없음) — idpArn=%s", idpArn)

			// 모든 체크 통과 — SAML Assertion 발급 및 STS 호출
			samlAssertion, err := s.keycloakService.GetSamlAssertionByServiceAccount(ctx, samlClientAudience)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting SAML assertion for Alibaba: %v", err)
				return nil, fmt.Errorf("SAML Assertion 발급 실패: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling Alibaba AssumeRoleWithSAML...")
			return s.alibabaCredService.AssumeRoleWithSAML(ctx, idpArn, roleArn, samlAssertion, region)
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "azure":
		switch authMethod {
		case model.AuthMethodOIDC:
			tenantID := ""
			clientID := ""
			if targetCspRole.CspIdpConfig != nil {
				tenantID = targetCspRole.CspIdpConfig.Config["tenant_id"]
				clientID = targetCspRole.CspIdpConfig.Config["client_id"]
			}
			if tenantID == "" || clientID == "" {
				return nil, fmt.Errorf("Azure OIDC requires tenant_id and client_id in CspIdpConfig")
			}
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token for Azure: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token for Azure: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling Azure GetTokenByFederatedCredential...")
			return s.azureCredService.GetTokenByFederatedCredential(ctx, tenantID, clientID, impersonationToken.AccessToken)
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "tencent":
		switch authMethod {
		case model.AuthMethodOIDC:
			secretID := ""
			secretKey := ""
			if targetCspRole.CspIdpConfig != nil {
				secretID = targetCspRole.CspIdpConfig.Config["secret_id"]
				secretKey = targetCspRole.CspIdpConfig.Config["secret_key"]
			}
			// SAML 경로와 동일하게 secret_id/secret_key 설정을 요구한다. Authorization: SKIP 특성상
			// STS 호출 자체에는 필요 없을 수 있지만(SAML에서 확인된 내용), 일관성을 위해 유지 —
			// 불필요 여부 확인 및 요건 완화는 이 작업 범위 밖.
			if secretID == "" || secretKey == "" {
				return nil, fmt.Errorf("Tencent OIDC requires secret_id and secret_key in CspIdpConfig")
			}
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token for Tencent: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token for Tencent: %w", err)
			}
			// GCP/Alibaba OIDC와 동일한 이유로 AccessToken이 아니라 IDToken을 사용해야 한다 —
			// Tencent STS의 aud 검증은 등록된 OIDC Provider의 Client ID와 일치하는 ID Token을 요구한다.
			// ProviderId는 실 API 검증 결과 문서 예시의 리터럴 "OIDC"가 아니라 CAM에 등록한
			// OIDC Provider의 실제 Name이어야 한다 — 리터럴 "OIDC"를 보내면 "identity no exist"로
			// 항상 실패한다(034 태스크 Tencent OIDC 실인프라 검증에서 발견). idpArn은
			// "qcs::cam::uin/{uin}:oidc-provider/{name}" 형식이므로 마지막 "/" 뒤의 Name을 추출한다.
			providerName := idpArn
			if idx := strings.LastIndex(idpArn, "/"); idx != -1 {
				providerName = idpArn[idx+1:]
			}
			log.Printf("[CSP_CREDENTIAL] Calling Tencent AssumeRoleWithWebIdentity... ProviderId: %s", providerName)
			return s.tencentCredService.AssumeRoleWithWebIdentity(ctx, secretID, secretKey, roleArn, providerName, impersonationToken.IDToken, region)
		case model.AuthMethodSAML:
			secretID := ""
			secretKey := ""
			if targetCspRole.CspIdpConfig != nil {
				secretID = targetCspRole.CspIdpConfig.Config["secret_id"]
				secretKey = targetCspRole.CspIdpConfig.Config["secret_key"]
			}
			if secretID == "" || secretKey == "" {
				return nil, fmt.Errorf("Tencent SAML requires secret_id and secret_key in CspIdpConfig")
			}
			samlClientAudience := idpArn
			if extConfig, ok := targetCspRole.ExtendedConfig["saml_client_id"].(string); ok && extConfig != "" {
				samlClientAudience = extConfig
			}
			// 사전 체크: saml_client_id 필수(위의 IdP ARN 대체는 쓰지 않음), Keycloak SAML 클라이언트·Role mapper
			var err error
			if samlClientAudience, err = s.samlPrecheck(ctx, "tencent", targetCspRole); err != nil {
				return nil, err
			}
			samlAssertion, err := s.keycloakService.GetSamlAssertionByServiceAccount(ctx, samlClientAudience)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting SAML assertion for Tencent: %v", err)
				return nil, fmt.Errorf("failed to get SAML assertion for Tencent: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling Tencent AssumeRoleWithSAML...")
			return s.tencentCredService.AssumeRoleWithSAML(ctx, secretID, secretKey, roleArn, idpArn, samlAssertion, region)
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "ibm":
		switch authMethod {
		case model.AuthMethodOIDC:
			profileID := ""
			if targetCspRole.CspIdpConfig != nil {
				profileID = targetCspRole.CspIdpConfig.Config["profile_id"]
			}
			if profileID == "" {
				return nil, fmt.Errorf("IBM OIDC requires profile_id in CspIdpConfig")
			}
			impersonationToken, err := s.keycloakService.GetImpersonationTokenByServiceAccount(ctx)
			if err != nil {
				log.Printf("[CSP_CREDENTIAL] Error getting impersonation token for IBM: %v", err)
				return nil, fmt.Errorf("failed to get impersonation token for IBM: %w", err)
			}
			log.Printf("[CSP_CREDENTIAL] Calling IBM GetTokenByTrustedProfile...")
			return s.ibmCredService.GetTokenByTrustedProfile(ctx, profileID, impersonationToken.AccessToken)
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			return nil, ErrUnsupportedAuthMethod
		}
	case "ncp", "nhn", "kt", "openstack":
		switch authMethod {
		case model.AuthMethodSecretKey:
			return getSecretKeyCredentials(cspType, targetCspRole.CspIdpConfig, region)
		default:
			log.Printf("[CSP_CREDENTIAL] %s: federation not yet implemented (authMethod=%s)", cspType, authMethod)
			return nil, ErrUnsupportedAuthMethod
		}
	default:
		log.Printf("[CSP_CREDENTIAL] Error: Unsupported CSP type: %s", cspType)
		return nil, ErrUnsupportedCspType
	}
}

// getSecretKeyCredentials SECRET_KEY 방식: CspIdpConfig에 저장된 키를 직접 반환
func getSecretKeyCredentials(cspType string, idpConfig *model.CspIdpConfig, region string) (*model.CspCredentialResponse, error) {
	if idpConfig == nil {
		return nil, fmt.Errorf("IDP config is not set for SECRET_KEY authentication")
	}
	accessKeyID := idpConfig.GetAccessKeyID()
	secretAccessKey := idpConfig.GetSecretAccessKey()
	if accessKeyID == "" || secretAccessKey == "" {
		return nil, fmt.Errorf("access_key_id or secret_access_key is not configured in IDP config")
	}
	return &model.CspCredentialResponse{
		CspType:         cspType,
		AccessKeyId:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		Region:          region,
	}, nil
}

// GetUserWorkspaceRoles 사용자의 워크스페이스 역할 목록 조회
func (s *CspCredentialService) GetUserWorkspaceRoles(userID, workspaceID uint) ([]model.UserWorkspaceRole, error) {
	var roles []model.UserWorkspaceRole
	if err := s.db.Where("user_id = ? AND workspace_id = ?", userID, workspaceID).Find(&roles).Error; err != nil {
		return nil, err
	}
	return roles, nil
}

// GetUserWorkspaceRoleIDs 사용자의 워크스페이스 역할 ID 목록 조회
func (s *CspCredentialService) GetUserWorkspaceRoleIDs(userID uint) ([]uint, error) {
	var userWorkspaceRoles []model.UserWorkspaceRole
	if err := s.db.Where("user_id = ?", userID).Find(&userWorkspaceRoles).Error; err != nil {
		return nil, fmt.Errorf("failed to get user workspace roles: %w", err)
	}

	roleIDs := make([]uint, len(userWorkspaceRoles))
	for i, role := range userWorkspaceRoles {
		roleIDs[i] = role.RoleID
	}
	return roleIDs, nil
}

// GetUserWorkspaceRoleNames 사용자의 워크스페이스 역할 이름 목록 조회
func (s *CspCredentialService) GetUserWorkspaceRoleNames(userID uint) ([]string, error) {
	var userWorkspaceRoles []model.UserWorkspaceRole
	if err := s.db.Preload("Role").Where("user_id = ?", userID).Find(&userWorkspaceRoles).Error; err != nil {
		return nil, fmt.Errorf("failed to get user workspace roles: %w", err)
	}

	roleNames := make([]string, len(userWorkspaceRoles))
	for i, role := range userWorkspaceRoles {
		roleNames[i] = role.Role.Name
	}
	return roleNames, nil
}

// GetUserPlatformRoleIDs 사용자의 플랫폼 역할 ID 목록 조회
func (s *CspCredentialService) GetUserPlatformRoleIDs(userID uint) ([]uint, error) {
	var userRoles []model.UserPlatformRole
	if err := s.db.Where("user_id = ?", userID).Find(&userRoles).Error; err != nil {
		return nil, fmt.Errorf("failed to get user platform roles: %w", err)
	}

	roleIDs := make([]uint, len(userRoles))
	for i, role := range userRoles {
		roleIDs[i] = role.RoleID
	}
	return roleIDs, nil
}

// GetUserPlatformRoleNames 사용자의 플랫폼 역할 이름 목록 조회
func (s *CspCredentialService) GetUserPlatformRoleNames(userID uint) ([]string, error) {
	var userRoles []model.UserPlatformRole
	if err := s.db.Preload("Role").Where("user_id = ?", userID).Find(&userRoles).Error; err != nil {
		return nil, fmt.Errorf("failed to get user platform roles: %w", err)
	}

	roleNames := make([]string, len(userRoles))
	for i, role := range userRoles {
		roleNames[i] = role.Role.Name
	}
	return roleNames, nil
}

// idpConfigIDString 오류 안내용 IdP Config ID (미연결이면 "-")
func idpConfigIDString(role *model.CspRole) string {
	if role == nil || role.CspIdpConfigID == nil {
		return "-"
	}
	return fmt.Sprintf("%d", *role.CspIdpConfigID)
}

// ErrSAMLConfigMissing SAML 발급에 필요한 설정(saml_client_id, Keycloak SAML 클라이언트·Role mapper)이 없는 것을 확인함.
// errors.Is 로 판별한다. Keycloak 로그인·조회·응답 오류처럼 확인하지 못한 경우에는 쓰지 않는다.
var ErrSAMLConfigMissing = errors.New("SAML configuration is missing")

// SAMLConfigMissingError 무엇이 없는지와 조치를 담는 오류. 응답에 나가므로 token·secret·외부 응답 본문을 넣지 않는다
type SAMLConfigMissingError struct {
	Msg string
}

func (e *SAMLConfigMissingError) Error() string { return e.Msg }

// Is errors.Is(err, ErrSAMLConfigMissing)
func (e *SAMLConfigMissingError) Is(target error) bool { return target == ErrSAMLConfigMissing }

func samlConfigMissingErrorf(format string, args ...interface{}) error {
	return &SAMLConfigMissingError{Msg: fmt.Sprintf(format, args...)}
}

// samlClientIDMissingError CspRole 에 extendedConfig.saml_client_id 가 없을 때의 설정 누락 오류.
// SAML 클라이언트 ID 는 CspRole 에서만 읽는다(env 대체 없음). 예시 값은 AWS 만 고정값이 있다.
func samlClientIDMissingError(cspRoleID uint, cspType string) error {
	example := "<Keycloak SAML 클라이언트 ID>"
	if cspType == "aws" {
		example = awsSamlClientIDExample
	}
	return samlConfigMissingErrorf("[설정 누락: DB] CspRole(id=%d)에 saml_client_id 미등록. "+
		"조치: PUT /api/roles/csp/id/%d {\"extendedConfig\":{\"saml_client_id\":\"%s\"}}",
		cspRoleID, cspRoleID, example)
}

// awsSamlClientIDExample AWS SAML 의 Keycloak SAML 클라이언트 ID (assertion Audience). 안내 문구에만 쓴다
const awsSamlClientIDExample = "urn:amazon:webservices"

// samlDefaultExchangeHint Keycloak SAML 클라이언트 확인 실패 시 함께 알리는 교환 권한 조치
const samlDefaultExchangeHint = "(2) token-exchange permission에서 mciam-oidc-Client policy 연결"

// samlPrecheck gcp·alibaba·tencent SAML 발급 사전 체크.
//   - Check 1: CspRole extendedConfig.saml_client_id 필수 (IdP identifier 로 대신하지 않는다)
//   - Check 2: Keycloak 에 그 SAML 클라이언트가 있는지(gcp 는 존재만, 그 밖은 Role attribute mapper 까지)
//
// aws 는 saml_client_id 를 소속 IdP Config 에서도 읽고 서비스 계정 방식 확인이 있어 Check 1 이 다르다(Check 2 는 같은 함수).
func (s *CspCredentialService) samlPrecheck(ctx context.Context, cspType string, role *model.CspRole) (string, error) {
	audience, _ := role.ExtendedConfig["saml_client_id"].(string)
	audience = strings.TrimSpace(audience)
	if audience == "" {
		return "", samlClientIDMissingError(role.ID, cspType)
	}
	log.Printf("[CSP_CREDENTIAL] Check 1 PASS: saml_client_id=%s (CspRole %d)", audience, role.ID)
	if err := s.checkKeycloakSamlClient(ctx, cspType, audience, samlDefaultExchangeHint); err != nil {
		return "", err
	}
	return audience, nil
}

// checkKeycloakSamlClient SAML 사전 체크 Check 2. Role 을 SAML 속성으로 넘기지 않는 gcp 는 클라이언트 존재만 확인한다
func (s *CspCredentialService) checkKeycloakSamlClient(ctx context.Context, cspType, audience, exchangeHint string) error {
	check := s.keycloakService.CheckSAMLClientConfig
	if cspType == "gcp" {
		check = s.keycloakService.CheckSAMLClientExists
	}
	if _, err := check(ctx, audience); err != nil {
		return fmt.Errorf("[설정 누락: Keycloak] SAML 클라이언트 '%s' 확인 실패: %w. "+
			"조치: (1) Keycloak Clients에서 '%s' SAML 클라이언트 등록 %s",
			audience, err, audience, exchangeHint)
	}
	log.Printf("[CSP_CREDENTIAL] Check 2 PASS: Keycloak SAML client '%s' 확인", audience)
	return nil
}
