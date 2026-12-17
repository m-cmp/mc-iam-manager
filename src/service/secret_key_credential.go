package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/m-cmp/mc-iam-manager/model"
)

// ErrSecretKeyConfigInvalid SECRET_KEY 방식 IdP Config 에 CSP 별 필수 키가 없거나 형식이 잘못됨 (설정 오류, HTTP 400)
var ErrSecretKeyConfigInvalid = errors.New("invalid SECRET_KEY config")

// secretKeySpec CSP 별 SECRET_KEY 설정.
//   - configKeys: IdP Config.config 에 저장하는 키(snake_case)와 응답 credential 의 키 이름.
//     응답 키 이름은 cb-tumblebug credential 키와 같아, 받은 값을 그대로 연결 등록에 쓸 수 있다.
//   - keyPair: 키 한 쌍으로 된 CSP. 하위 호환을 위해 accessKeyId·secretAccessKey 도 계속 채운다.
//   - saveBlocked: 비어 있지 않으면 이 CSP 의 SECRET_KEY Config 를 새로 저장하지 못한다(생성, config 수정 → 400).
//     값은 오류 메시지에 붙는 안내다. 이미 저장된 Config 의 발급·readiness 는 configKeys 정의대로 그대로 동작한다.
type secretKeySpec struct {
	configKeys  []secretKeyField
	keyPair     bool
	saveBlocked string
}

type secretKeyField struct {
	config   string
	response string
}

// gcpServiceAccountKeyJSON GCP SECRET_KEY 의 Config 키. 값은 서비스 계정 JSON 키 파일 내용 전체다
const gcpServiceAccountKeyJSON = "service_account_key_json"

var keyPairFields = func(id, secret string) []secretKeyField {
	return []secretKeyField{{"access_key_id", id}, {"secret_access_key", secret}}
}

var openStackFields = func(scopeConfig, scopeResponse string) []secretKeyField {
	return []secretKeyField{
		{"identity_endpoint", "IdentityEndpoint"},
		{"username", "Username"},
		{"password", "Password"},
		{"domain_name", "DomainName"},
		{scopeConfig, scopeResponse},
	}
}

var secretKeySpecs = map[string]secretKeySpec{
	// aws SECRET_KEY 는 사용자 결정으로 막음(2026-12-17): aws 는 OIDC·SAML 로 임시자격증명을 받는다.
	// 다시 쓰려면 아래 saveBlocked 를 빈 문자열로 바꾼다(키 정의는 그대로 두었다).
	"aws": {configKeys: keyPairFields("aws_access_key_id", "aws_secret_access_key"), keyPair: true,
		saveBlocked: "aws does not use SECRET_KEY; use an OIDC or SAML IdP config for aws"},
	"alibaba": {configKeys: keyPairFields("AccessKeyId", "AccessKeySecret"), keyPair: true},
	"tencent": {configKeys: keyPairFields("SecretId", "SecretKey"), keyPair: true},
	"ncp":     {configKeys: keyPairFields("ncloud_access_key", "ncloud_secret_key"), keyPair: true},
	// gcp: JSON 키 하나를 저장하고, 응답에는 JSON 안의 값을 나눠 담는다 (gcpCredential)
	"gcp": {configKeys: []secretKeyField{{gcpServiceAccountKeyJSON, ""}}},
	"azure": {configKeys: []secretKeyField{
		{"tenant_id", "tenantId"}, {"client_id", "clientId"}, {"client_secret", "clientSecret"}, {"subscription_id", "subscriptionId"},
	}},
	"nhn":       {configKeys: openStackFields("tenant_id", "TenantId")},
	"kt":        {configKeys: openStackFields("project_id", "ProjectID")},
	"openstack": {configKeys: openStackFields("project_id", "ProjectID")},
}

// defaultSecretKeySpec 표에 없는 CSP(예: ibm). 이전과 같이 키 한 쌍만 요구하고 credential 은 채우지 않는다
var defaultSecretKeySpec = secretKeySpec{configKeys: keyPairFields("", ""), keyPair: true}

func secretKeySpecFor(cspType string) secretKeySpec {
	if spec, ok := secretKeySpecs[strings.ToLower(cspType)]; ok {
		return spec
	}
	return defaultSecretKeySpec
}

// secretKeyRequiredConfigKeys SECRET_KEY IdP Config 의 CSP 별 필수 키. 저장 검증·readiness·발급이 같은 정의를 쓴다
func secretKeyRequiredConfigKeys(cspType string) []string {
	spec := secretKeySpecFor(cspType)
	keys := make([]string, 0, len(spec.configKeys))
	for _, f := range spec.configKeys {
		keys = append(keys, f.config)
	}
	return keys
}

// gcpRequiredKeyFields GCP 서비스 계정 JSON 키에 있어야 하는 필드
var gcpRequiredKeyFields = []string{"client_email", "private_key", "project_id"}

// gcpCredentialFields 응답 credential 에 담는 GCP JSON 키 필드 (있는 것만)
var gcpCredentialFields = []string{"client_id", "client_email", "private_key_id", "private_key", "project_id"}

func parseGcpServiceAccountKey(raw string) (map[string]string, error) {
	var key map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &key); err != nil {
		return nil, fmt.Errorf("%w: %s is not valid JSON", ErrSecretKeyConfigInvalid, gcpServiceAccountKeyJSON)
	}
	out := map[string]string{}
	for k, v := range key {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	var missing []string
	for _, f := range gcpRequiredKeyFields {
		if strings.TrimSpace(out[f]) == "" {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s is missing %s", ErrSecretKeyConfigInvalid, gcpServiceAccountKeyJSON, strings.Join(missing, ", "))
	}
	return out, nil
}

// secretKeySaveBlocked SECRET_KEY Config 를 저장하지 못하게 한 CSP 면 그 안내를 돌려준다 (secretKeySpecs 의 saveBlocked)
func secretKeySaveBlocked(cspType string) string {
	return secretKeySpecFor(cspType).saveBlocked
}

// validateSecretKeyConfig SECRET_KEY Config 에 CSP 별 필수 키가 모두 있는지(gcp 는 JSON 내용까지) 확인한다
func validateSecretKeyConfig(cspType string, config map[string]string) error {
	var missing []string
	for _, k := range secretKeyRequiredConfigKeys(cspType) {
		if strings.TrimSpace(config[k]) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%w: %s SECRET_KEY config requires %s (missing: %s)", ErrSecretKeyConfigInvalid,
			strings.ToLower(cspType), strings.Join(secretKeyRequiredConfigKeys(cspType), ", "), strings.Join(missing, ", "))
	}
	if strings.EqualFold(cspType, "gcp") {
		if _, err := parseGcpServiceAccountKey(config[gcpServiceAccountKeyJSON]); err != nil {
			return err
		}
	}
	return nil
}

// getSecretKeyCredentials SECRET_KEY 방식: CspIdpConfig 에 저장된 장기 자격증명을 CSP 형식으로 돌려준다
func getSecretKeyCredentials(cspType string, idpConfig *model.CspIdpConfig, region string) (*model.CspCredentialResponse, error) {
	if idpConfig == nil {
		return nil, fmt.Errorf("%w: IDP config is not set for SECRET_KEY authentication", ErrSecretKeyConfigInvalid)
	}
	if err := validateSecretKeyConfig(cspType, idpConfig.Config); err != nil {
		return nil, err
	}
	spec := secretKeySpecFor(cspType)
	resp := &model.CspCredentialResponse{CspType: cspType, Region: region}
	if spec.keyPair {
		resp.AccessKeyId = idpConfig.GetAccessKeyID()
		resp.SecretAccessKey = idpConfig.GetSecretAccessKey()
	}
	switch {
	case strings.EqualFold(cspType, "gcp"):
		key, _ := parseGcpServiceAccountKey(idpConfig.Config[gcpServiceAccountKeyJSON])
		resp.Credential = map[string]string{}
		for _, f := range gcpCredentialFields {
			if v := key[f]; v != "" {
				resp.Credential[f] = v
			}
		}
	default:
		if _, known := secretKeySpecs[strings.ToLower(cspType)]; !known {
			break
		}
		resp.Credential = map[string]string{}
		for _, f := range spec.configKeys {
			resp.Credential[f.response] = idpConfig.Config[f.config]
		}
	}
	return resp, nil
}
