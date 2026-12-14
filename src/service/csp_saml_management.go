package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/m-cmp/mc-iam-manager/model"
)

// 관리용 SAML 인증 (IAM-TECH-058).
// 관리용은 management_saml_client_id, 사용자 발급은 saml_client_id 만 쓰고 서로 대신하지 않는다.
// 두 클라이언트가 같으면 관리용 Role 이 사용자용 assertion 에 들어갈 수 있으므로 저장할 때와 쓸 때 모두 거절한다.

const (
	configKeyManagementSamlClient = "management_saml_client_id"
	configKeyUserSamlClient       = "saml_client_id"

	defaultManagementSamlClient = "https://signin.aws.amazon.com/saml"
	// 사용자용 기본값은 awsSamlClientIDExample(urn:amazon:webservices) 이다
)

// IdpConfigRequestError IdP Config 요청 값 오류 (핸들러는 400)
type IdpConfigRequestError struct {
	Msg string
}

func (e *IdpConfigRequestError) Error() string { return e.Msg }

// IsIdpConfigRequestError err 가 IdpConfigRequestError 인지 확인한다
func IsIdpConfigRequestError(err error) bool {
	var e *IdpConfigRequestError
	return errors.As(err, &e)
}

func idpConfigRequestErrorf(format string, args ...interface{}) error {
	return &IdpConfigRequestError{Msg: fmt.Sprintf(format, args...)}
}

func idpConfigValue(cfg *model.CspIdpConfig, key string) string {
	if cfg == nil || cfg.Config == nil || strings.TrimSpace(cfg.Config[key]) == "" {
		return ""
	}
	return cfg.Config[key]
}

func isAwsSamlConfig(cfg *model.CspIdpConfig) bool {
	return cfg != nil && cfg.AuthMethod == model.AuthMethodSAML && cfg.CspAccount != nil && cfg.CspAccount.CspType == "aws"
}

// missingManagementSamlKeys 관리용 SAML 인증에 필요한데 없는 키
func missingManagementSamlKeys(cfg *model.CspIdpConfig) []string {
	var missing []string
	for _, key := range []string{"role_arn", "saml_provider_arn", configKeyManagementSamlClient} {
		if idpConfigValue(cfg, key) == "" {
			missing = append(missing, key)
		}
	}
	return missing
}

// checkSamlClientSeparation cfg 의 관리용·사용자용 SAML 클라이언트가 겹치지 않는지 확인한다.
// Keycloak realm 을 함께 쓰므로 다른 Config 와도 비교한다. 새 키가 없는 Config 는 검사하지 않는다(기존 동작).
// 사용자용 값이 비어 있어도 기본 클라이언트와 비교하므로 키를 빼서 우회할 수 없다.
func checkSamlClientSeparation(cfg *model.CspIdpConfig, all []*model.CspIdpConfig) error {
	if !isAwsSamlConfig(cfg) {
		return nil
	}
	mgmt, user := idpConfigValue(cfg, configKeyManagementSamlClient), idpConfigValue(cfg, configKeyUserSamlClient)
	if mgmt == "" && user == "" {
		return nil
	}
	if mgmt != "" && (mgmt == user || mgmt == awsSamlClientIDExample) {
		return idpConfigRequestErrorf("%s %q is the user SAML client; use a separate Keycloak client for management (for example %s)",
			configKeyManagementSamlClient, mgmt, defaultManagementSamlClient)
	}
	if user == defaultManagementSamlClient {
		return idpConfigRequestErrorf("%s %q is reserved for management", configKeyUserSamlClient, user)
	}
	for _, other := range all {
		if !isAwsSamlConfig(other) || (cfg.ID != 0 && other.ID == cfg.ID) {
			continue
		}
		if o := idpConfigValue(other, configKeyManagementSamlClient); user != "" && user == o {
			return idpConfigRequestErrorf("%s %q is the management SAML client of IdP config %d (%s)", configKeyUserSamlClient, user, other.ID, other.Name)
		}
		if o := idpConfigValue(other, configKeyUserSamlClient); mgmt != "" && mgmt == o {
			return idpConfigRequestErrorf("%s %q is the user SAML client of IdP config %d (%s)", configKeyManagementSamlClient, mgmt, other.ID, other.Name)
		}
	}
	return nil
}

// checkRolesDoNotUseClient 관리용 클라이언트를 사용자 발급용으로 지정한 CspRole 이 없는지 확인한다
func checkRolesDoNotUseClient(mgmt string, roles []*model.CspRole) error {
	if mgmt == "" {
		return nil
	}
	for _, role := range roles {
		if v, _ := role.ExtendedConfig[configKeyUserSamlClient].(string); v == mgmt {
			return idpConfigRequestErrorf("%s %q is used as the user SAML client of CSP role %d (%s)", configKeyManagementSamlClient, mgmt, role.ID, role.Name)
		}
	}
	return nil
}

// validateSamlClients 저장하기 전의 확인 (Config 생성·수정, Keycloak 설정)
func (s *CspIdpConfigService) validateSamlClients(cfg *model.CspIdpConfig) error {
	if !isAwsSamlConfig(cfg) ||
		(idpConfigValue(cfg, configKeyManagementSamlClient) == "" && idpConfigValue(cfg, configKeyUserSamlClient) == "") {
		return nil
	}
	all, err := s.cspIdpConfigRepo.List(nil)
	if err != nil {
		return fmt.Errorf("failed to list IdP configs: %w", err)
	}
	if err := checkSamlClientSeparation(cfg, all); err != nil {
		return err
	}
	mgmt := idpConfigValue(cfg, configKeyManagementSamlClient)
	if mgmt == "" {
		return nil
	}
	var roles []*model.CspRole
	if err := s.db.Select("id", "name", "extended_config").Find(&roles).Error; err != nil {
		return fmt.Errorf("failed to list CSP roles: %w", err)
	}
	return checkRolesDoNotUseClient(mgmt, roles)
}

// samlStsCaller AssumeRoleWithSAML 호출 (테스트는 fake). 이 API 는 서명이 필요 없다
type samlStsCaller func(ctx context.Context, region string, in *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error)

func callAssumeRoleWithSAML(ctx context.Context, region string, in *sts.AssumeRoleWithSAMLInput) (*sts.AssumeRoleWithSAMLOutput, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}
	return sts.NewFromConfig(cfg).AssumeRoleWithSAML(ctx, in)
}

// assumeManagementRoleWithSaml 관리용 교환 클라이언트로 받은 assertion 으로 Config 의 관리용 Role 을 assume 한다.
// 세션 이름은 assertion 에서 정해진다(service-account-<교환 클라이언트>).
func (s *CspIdpConfigService) assumeManagementRoleWithSaml(ctx context.Context, cfg *model.CspIdpConfig, roleArn string, durationSeconds int32, region string) (*model.TempCredential, error) {
	if missing := missingManagementSamlKeys(cfg); len(missing) > 0 {
		return nil, fmt.Errorf("IdP config %d (%s) is missing %s for SAML management", cfg.ID, cfg.Name, strings.Join(missing, ", "))
	}
	if roleArn != cfg.Config["role_arn"] {
		return nil, fmt.Errorf("SAML management of IdP config %d can only assume its own role_arn", cfg.ID)
	}
	// 계정 정보가 없으면 분리 검사를 할 수 없으므로 진행하지 않는다
	if !isAwsSamlConfig(cfg) {
		return nil, fmt.Errorf("SAML management supports only aws SAML IdP configs (IdP config %d)", cfg.ID)
	}
	if err := s.validateSamlClients(cfg); err != nil {
		return nil, err
	}

	issuer, call := s.samlIssuer, s.samlSts
	if issuer == nil {
		issuer = defaultSamlIssuer
	}
	if call == nil {
		call = callAssumeRoleWithSAML
	}
	assertion, err := issuer.Issue(ctx, SamlExchangeClientManagement, cfg.Config[configKeyManagementSamlClient])
	if err != nil {
		return nil, fmt.Errorf("failed to get the management SAML assertion: %w", err)
	}
	out, err := call(ctx, region, &sts.AssumeRoleWithSAMLInput{
		RoleArn:         aws.String(roleArn),
		PrincipalArn:    aws.String(cfg.Config["saml_provider_arn"]),
		SAMLAssertion:   aws.String(assertion),
		DurationSeconds: aws.Int32(durationSeconds),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to assume role with SAML: %w", err)
	}
	if out == nil || out.Credentials == nil || out.Credentials.AccessKeyId == nil || out.Credentials.SecretAccessKey == nil ||
		out.Credentials.SessionToken == nil || out.Credentials.Expiration == nil {
		return nil, errors.New("AWS STS returned incomplete credentials for AssumeRoleWithSAML")
	}
	return &model.TempCredential{
		Provider:        "aws",
		AuthType:        "saml",
		AccessKeyId:     *out.Credentials.AccessKeyId,
		SecretAccessKey: *out.Credentials.SecretAccessKey,
		SessionToken:    *out.Credentials.SessionToken,
		Region:          region,
		IssuedAt:        time.Now(),
		ExpiresAt:       *out.Credentials.Expiration,
		IsActive:        true,
	}, nil
}
