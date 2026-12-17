package service

// SECRET_KEY 자격증명: CSP 별 Config 필수 키(저장·readiness·계정 검증·발급 공통)와 응답 형식

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 테스트용 가짜 값만 쓴다
func gcpKeyJSON(t *testing.T, drop ...string) string {
	t.Helper()
	k := map[string]string{"type": "service_account", "project_id": "p1", "private_key_id": "kid1", "private_key": "-----BEGIN PRIVATE KEY-----\nAAA\n-----END PRIVATE KEY-----\n",
		"client_email": "sa@p1.iam.gserviceaccount.com", "client_id": "123"}
	for _, d := range drop {
		delete(k, d)
	}
	b, err := json.Marshal(k)
	require.NoError(t, err)
	return string(b)
}

var openStackCfg = map[string]string{"identity_endpoint": "https://id.example.invalid/v3", "username": "u", "password": "p", "domain_name": "d"}

func withKey(m map[string]string, k, v string) map[string]string {
	out := map[string]string{k: v}
	for a, b := range m {
		out[a] = b
	}
	return out
}

func TestSecretKeyCredentials_PerCsp(t *testing.T) {
	pair := map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}
	cases := []struct {
		csp        string
		cfg        map[string]string
		credential map[string]string
		keyPair    bool
	}{
		{"aws", pair, map[string]string{"aws_access_key_id": "AK", "aws_secret_access_key": "SK"}, true},
		{"alibaba", pair, map[string]string{"AccessKeyId": "AK", "AccessKeySecret": "SK"}, true},
		{"tencent", pair, map[string]string{"SecretId": "AK", "SecretKey": "SK"}, true},
		{"ncp", pair, map[string]string{"ncloud_access_key": "AK", "ncloud_secret_key": "SK"}, true},
		{"azure", map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub"},
			map[string]string{"tenantId": "t", "clientId": "c", "clientSecret": "s", "subscriptionId": "sub"}, false},
		// 예전 형식 키(access_key_id)가 남아 있어도 키 쌍이 아닌 CSP 는 accessKeyId 를 채우지 않는다
		{"azure", map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub", "access_key_id": "AK", "secret_access_key": "SK"},
			map[string]string{"tenantId": "t", "clientId": "c", "clientSecret": "s", "subscriptionId": "sub"}, false},
		{"nhn", withKey(openStackCfg, "tenant_id", "tn"),
			map[string]string{"IdentityEndpoint": "https://id.example.invalid/v3", "Username": "u", "Password": "p", "DomainName": "d", "TenantId": "tn"}, false},
		{"kt", withKey(openStackCfg, "project_id", "pj"),
			map[string]string{"IdentityEndpoint": "https://id.example.invalid/v3", "Username": "u", "Password": "p", "DomainName": "d", "ProjectID": "pj"}, false},
		{"openstack", withKey(openStackCfg, "project_id", "pj"),
			map[string]string{"IdentityEndpoint": "https://id.example.invalid/v3", "Username": "u", "Password": "p", "DomainName": "d", "ProjectID": "pj"}, false},
		{"gcp", map[string]string{gcpServiceAccountKeyJSON: gcpKeyJSON(t)},
			map[string]string{"client_id": "123", "client_email": "sa@p1.iam.gserviceaccount.com", "private_key_id": "kid1",
				"private_key": "-----BEGIN PRIVATE KEY-----\nAAA\n-----END PRIVATE KEY-----\n", "project_id": "p1"}, false},
		// 설계 표에 없는 CSP 는 이전과 같이 키 한 쌍만 (credential 없음)
		{"ibm", pair, nil, true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/%d", tc.csp, len(tc.cfg)), func(t *testing.T) {
			require.NoError(t, validateSecretKeyConfig(tc.csp, tc.cfg))
			cred, err := getSecretKeyCredentials(tc.csp, &model.CspIdpConfig{AuthMethod: model.AuthMethodSecretKey, Config: tc.cfg}, "r1")
			require.NoError(t, err)
			assert.Equal(t, tc.csp, cred.CspType)
			assert.Equal(t, "r1", cred.Region)
			assert.Equal(t, tc.credential, cred.Credential)
			if tc.keyPair {
				assert.Equal(t, "AK", cred.AccessKeyId, "하위 호환: 키 쌍 CSP 는 accessKeyId 도 채운다")
				assert.Equal(t, "SK", cred.SecretAccessKey)
			} else {
				assert.Empty(t, cred.AccessKeyId)
				assert.Empty(t, cred.SecretAccessKey)
			}
			assert.True(t, cred.Expiration.IsZero(), "장기 자격증명은 만료가 없다")
		})
	}
}

func TestSecretKeyConfig_Invalid(t *testing.T) {
	cases := []struct {
		name, csp, contains string
		cfg                 map[string]string
	}{
		{"aws 키 없음", "aws", "missing: access_key_id, secret_access_key", map[string]string{}},
		{"aws secret 공백", "aws", "missing: secret_access_key", map[string]string{"access_key_id": "AK", "secret_access_key": "  "}},
		{"gcp 에 키 쌍만 (기존 형식)", "gcp", "missing: service_account_key_json", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}},
		{"gcp JSON 아님", "gcp", "not valid JSON", map[string]string{gcpServiceAccountKeyJSON: "{"}},
		{"gcp private_key 없음", "gcp", "missing private_key", map[string]string{gcpServiceAccountKeyJSON: gcpKeyJSON(t, "private_key")}},
		{"gcp 필드 여러 개 없음", "gcp", "missing client_email, private_key, project_id", map[string]string{gcpServiceAccountKeyJSON: `{"type":"service_account"}`}},
		{"azure 에 키 쌍만", "azure", "missing: client_id, client_secret, subscription_id, tenant_id", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}},
		{"nhn 에 project_id(kt 형식)", "nhn", "missing: tenant_id", withKey(openStackCfg, "project_id", "pj")},
		{"kt 에 tenant_id(nhn 형식)", "kt", "missing: project_id", withKey(openStackCfg, "tenant_id", "tn")},
		{"openstack password 없음", "openstack", "missing: password", map[string]string{"identity_endpoint": "e", "username": "u", "domain_name": "d", "project_id": "p"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSecretKeyConfig(tc.csp, tc.cfg)
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrSecretKeyConfigInvalid))
			assert.Contains(t, err.Error(), tc.contains)
			_, err = getSecretKeyCredentials(tc.csp, &model.CspIdpConfig{AuthMethod: model.AuthMethodSecretKey, Config: tc.cfg}, "")
			assert.True(t, errors.Is(err, ErrSecretKeyConfigInvalid), "발급도 같은 검사")
		})
	}
	_, err := getSecretKeyCredentials("aws", nil, "")
	assert.True(t, errors.Is(err, ErrSecretKeyConfigInvalid))
}

// readiness 의 필수 키가 발급·저장과 같은 정의다
func TestIdpConfigRequiredKeys_SecretKeyPerCsp(t *testing.T) {
	assert.Equal(t, []string{"access_key_id", "secret_access_key"}, idpConfigRequiredKeys("aws", model.AuthMethodSecretKey))
	assert.Equal(t, []string{gcpServiceAccountKeyJSON}, idpConfigRequiredKeys("gcp", model.AuthMethodSecretKey))
	assert.Equal(t, []string{"tenant_id", "client_id", "client_secret", "subscription_id"}, idpConfigRequiredKeys("azure", model.AuthMethodSecretKey))
	assert.Equal(t, []string{"identity_endpoint", "username", "password", "domain_name", "tenant_id"}, idpConfigRequiredKeys("nhn", model.AuthMethodSecretKey))
	assert.Equal(t, []string{"identity_endpoint", "username", "password", "domain_name", "project_id"}, idpConfigRequiredKeys("kt", model.AuthMethodSecretKey))
	assert.Equal(t, []string{"access_key_id", "secret_access_key"}, idpConfigRequiredKeys("ibm", model.AuthMethodSecretKey))
	for _, csp := range []string{"aws", "alibaba", "tencent", "ncp", "gcp", "azure", "nhn", "kt", "openstack", "ibm"} {
		assert.Equal(t, secretKeyRequiredConfigKeys(csp), idpConfigRequiredKeys(csp, model.AuthMethodSecretKey), csp)
	}
}

func secretKeyCredSvc(csp string, cfg map[string]string, idp, iam string) *CspCredentialService {
	mapping := buildMapping(constants.AuthMethodSecretKey, idp, iam, model.AuthMethodSecretKey, cfg)
	return newCredServiceWithMocks(credServiceDeps{
		aws: &mockAwsCredService{}, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, azure: &mockAzureCredService{},
		tencent: &mockTencentCredService{}, ibm: &mockIbmCredService{}, kc: oidcKC(),
		userRepo: &mockUserRepoForCred{role: stdUserRole()},
		mapRepo:  &mockCspMappingRepo{mapping: mapping},
	})
}

// 발급: SECRET_KEY 는 IdpIdentifier·IamIdentifier 없이도 발급되고 authMethod·longLived·credential 을 싣는다
func TestGetTemporaryCredentials_SecretKey_NoIdentifiers(t *testing.T) {
	cfg := map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub"}
	cred, err := secretKeyCredSvc("azure", cfg, "", "").GetTemporaryCredentials(context.Background(), 1, "kc", req("azure", "SECRET_KEY"))
	require.NoError(t, err)
	assert.Equal(t, "SECRET_KEY", cred.AuthMethod)
	assert.True(t, cred.LongLived)
	assert.Equal(t, "s", cred.Credential["clientSecret"])
	require.NotNil(t, cred.UsedRole, "기존 응답 필드는 그대로")
}

func TestGetTemporaryCredentials_SecretKey_MissingKeys(t *testing.T) {
	_, err := secretKeyCredSvc("gcp", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}, "", "").
		GetTemporaryCredentials(context.Background(), 1, "kc", req("gcp", "SECRET_KEY"))
	assert.True(t, errors.Is(err, ErrSecretKeyConfigInvalid), "%v", err)
}

// 발급: OIDC 응답은 authMethod=OIDC·longLived=false 만 더해지고 identifier 검사는 그대로
func TestGetTemporaryCredentials_OIDC_AuthMethodFields(t *testing.T) {
	aws := &mockAwsCredService{oidcResult: &model.CspCredentialResponse{CspType: "aws", AccessKeyId: "ASIA"}}
	mapping := buildMapping(constants.AuthMethodOIDC, idpArn, roleArn, model.AuthMethodOIDC, nil)
	svc := newCredServiceWithMocks(credServiceDeps{aws: aws, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, kc: oidcKC(),
		userRepo: &mockUserRepoForCred{role: stdUserRole()}, mapRepo: &mockCspMappingRepo{mapping: mapping}})
	cred, err := svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "OIDC"))
	require.NoError(t, err)
	assert.Equal(t, "OIDC", cred.AuthMethod)
	assert.False(t, cred.LongLived)
	assert.Nil(t, cred.Credential)

	mapping = buildMapping(constants.AuthMethodOIDC, "", roleArn, model.AuthMethodOIDC, nil)
	svc = newCredServiceWithMocks(credServiceDeps{aws: aws, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, kc: oidcKC(),
		userRepo: &mockUserRepoForCred{role: stdUserRole()}, mapRepo: &mockCspMappingRepo{mapping: mapping}})
	_, err = svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "OIDC"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "IDP ARN")
}

// IdP Config 저장: SECRET_KEY 는 CSP 별 필수 키가 없으면 요청 오류(400)
func TestIdpConfigSave_SecretKeyValidation(t *testing.T) {
	db := setupIdpServiceTestDB(t)
	svc := newIdpService(db)
	gcp := createCspAccount(t, db, "gcp-acc", "gcp")
	aws := createCspAccount(t, db, "aws-acc", "aws")
	ali := createCspAccount(t, db, "ali-acc", "alibaba")

	_, err := svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "g1", CspAccountID: gcp.ID, AuthMethod: model.AuthMethodSecretKey,
		Config: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}})
	require.Error(t, err)
	assert.True(t, IsIdpConfigRequestError(err), "%v", err)
	assert.Contains(t, err.Error(), "service_account_key_json")

	g, err := svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "g2", CspAccountID: gcp.ID, AuthMethod: model.AuthMethodSecretKey,
		Config: map[string]string{gcpServiceAccountKeyJSON: gcpKeyJSON(t)}})
	require.NoError(t, err)

	_, err = svc.UpdateCspIdpConfig(g.ID, &model.UpdateCspIdpConfigRequest{Config: map[string]string{gcpServiceAccountKeyJSON: "not json"}})
	assert.True(t, IsIdpConfigRequestError(err), "%v", err)
	_, err = svc.UpdateCspIdpConfig(g.ID, &model.UpdateCspIdpConfigRequest{Description: "설명만"})
	assert.NoError(t, err, "config 를 바꾸지 않으면 검사하지 않는다")

	_, err = svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "a1", CspAccountID: ali.ID, AuthMethod: model.AuthMethodSecretKey,
		Config: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}})
	assert.NoError(t, err, "기존 키 쌍 CSP 형식은 그대로 저장된다")

	_, err = svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "a2", CspAccountID: aws.ID, AuthMethod: model.AuthMethodOIDC,
		Config: map[string]string{"role_arn": "x"}})
	assert.NoError(t, err, "OIDC·SAML 은 이 검사를 하지 않는다")
}

// 계정 검증: SECRET_KEY 는 같은 정의로 확인
func TestValidateGenericRole_SecretKeyPerCsp(t *testing.T) {
	s := &CspAccountService{}
	check := func(csp string, cfg map[string]string) model.CspAccountValidationResult {
		var r model.CspAccountValidationResult
		s.validateGenericRole(context.Background(), &model.CspRole{CspType: csp, CspIdpConfig: &model.CspIdpConfig{AuthMethod: model.AuthMethodSecretKey, Config: cfg}}, &r)
		return r
	}
	r := check("gcp", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"})
	assert.False(t, r.Valid)
	assert.Contains(t, r.Error, "service_account_key_json")
	assert.True(t, check("gcp", map[string]string{gcpServiceAccountKeyJSON: gcpKeyJSON(t)}).Valid)
	assert.True(t, check("azure", map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub"}).Valid)
}

// aws SECRET_KEY 는 저장하지 못한다(생성·config 수정 400). 다른 CSP 의 SECRET_KEY, aws OIDC·SAML 은 그대로
func TestIdpConfigSave_AwsSecretKeyBlocked(t *testing.T) {
	db := setupIdpServiceTestDB(t)
	svc := newIdpService(db)
	aws := createCspAccount(t, db, "aws-acc", "aws")
	keys := map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}

	_, err := svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "aws-sk", CspAccountID: aws.ID, AuthMethod: model.AuthMethodSecretKey, Config: keys})
	require.Error(t, err)
	assert.True(t, IsIdpConfigRequestError(err), "400 으로 매핑되는 요청 오류: %v", err)
	assert.Contains(t, err.Error(), "use an OIDC or SAML IdP config for aws")
	var n int64
	require.NoError(t, db.Model(&model.CspIdpConfig{}).Where("name = ?", "aws-sk").Count(&n).Error)
	assert.Zero(t, n, "저장되지 않는다")

	_, err = svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "aws-sk-empty", CspAccountID: aws.ID, AuthMethod: model.AuthMethodSecretKey, Config: map[string]string{}})
	assert.Contains(t, fmt.Sprint(err), "use an OIDC or SAML", "키가 없어도 막힌 CSP 안내가 먼저 나온다")

	// 이미 저장돼 있던 aws SECRET_KEY Config (차단 전 데이터)
	old := &model.CspIdpConfig{Name: "aws-sk-old", CspAccountID: aws.ID, AuthMethod: model.AuthMethodSecretKey, Config: keys, IsActive: true}
	require.NoError(t, db.Create(old).Error)
	_, err = svc.UpdateCspIdpConfig(old.ID, &model.UpdateCspIdpConfigRequest{Config: map[string]string{"access_key_id": "AK2", "secret_access_key": "SK2"}})
	require.Error(t, err)
	assert.True(t, IsIdpConfigRequestError(err), "%v", err)
	var stored model.CspIdpConfig
	require.NoError(t, db.First(&stored, old.ID).Error)
	assert.Equal(t, "AK", stored.Config["access_key_id"], "막히면 config 는 바뀌지 않는다")
	inactive := false
	_, err = svc.UpdateCspIdpConfig(old.ID, &model.UpdateCspIdpConfigRequest{Description: "정리 예정", IsActive: &inactive})
	assert.NoError(t, err, "config 를 바꾸지 않는 수정(비활성화·설명)은 된다")
	// 이미 저장된 Config 의 발급은 이번 변경과 무관하게 키 정의대로 동작한다
	cred, err := getSecretKeyCredentials("aws", &stored, "ap-northeast-2")
	require.NoError(t, err)
	assert.Equal(t, "AK", cred.Credential["aws_access_key_id"])
	assert.Equal(t, []string{"access_key_id", "secret_access_key"}, secretKeyRequiredConfigKeys("aws"), "readiness 의 키 정의도 그대로")

	for _, tc := range []struct {
		csp string
		cfg map[string]string
	}{
		{"alibaba", keys}, {"tencent", keys}, {"ncp", keys},
		{"azure", map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub"}},
		{"nhn", map[string]string{"identity_endpoint": "e", "username": "u", "password": "p", "domain_name": "d", "tenant_id": "t"}},
		{"gcp", map[string]string{gcpServiceAccountKeyJSON: gcpKeyJSON(t)}},
	} {
		acc := createCspAccount(t, db, tc.csp+"-acc", tc.csp)
		_, err := svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: tc.csp + "-sk", CspAccountID: acc.ID, AuthMethod: model.AuthMethodSecretKey, Config: tc.cfg})
		assert.NoError(t, err, "%s SECRET_KEY 는 그대로 저장된다", tc.csp)
	}

	_, err = svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "aws-oidc", CspAccountID: aws.ID, AuthMethod: model.AuthMethodOIDC, Config: map[string]string{"role_arn": "x"}})
	assert.NoError(t, err, "aws OIDC 는 영향 없음")
	_, err = svc.CreateCspIdpConfig(&model.CreateCspIdpConfigRequest{Name: "aws-saml", CspAccountID: aws.ID, AuthMethod: model.AuthMethodSAML, Config: map[string]string{"saml_provider_arn": "arn:aws:iam::123456789012:saml-provider/p"}})
	assert.NoError(t, err, "aws SAML 은 영향 없음")
}
