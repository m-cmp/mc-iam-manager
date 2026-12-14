package service

// IAM-BUG-066: 관련 Role 이 없으면 AWS 정책 문서 조회도 계정 단위로 자동 선택한 Config 로 호출하고 관리용 자격증명 캐시를 재사용한다.
// AWS 에서 읽은 문서도 DB 문서와 같은 형식으로 돌려준다

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	docTestRoleArn    = "arn:aws:iam::111111111111:role/mciam-admin"
	docTestManagedArn = "arn:aws:iam::aws:policy/ReadOnlyAccess"
	docTestCustomArn  = "arn:aws:iam::111111111111:policy/mciam-a"
)

func TestGetPolicyDocument_ConfigSelection(t *testing.T) {
	oidc := func(name string) syncCfg {
		return syncCfg{name: name, method: model.AuthMethodOIDC, roleArn: docTestRoleArn}
	}
	saml := syncCfg{name: "saml", method: model.AuthMethodSAML}
	key := syncCfg{name: "key", method: model.AuthMethodSecretKey, roleArn: docTestRoleArn}
	inactive, other := oidc("oidc-inactive"), oidc("oidc-other")
	inactive.inactive, other.other = true, true

	cases := []struct {
		name string
		cfgs []syncCfg
		want string // 쓰는 Config (빈 값이면 400)
		msg  string
	}{
		{"SAML 이 먼저 + OIDC 1개 → OIDC", []syncCfg{saml, oidc("oidc")}, "oidc", ""},
		{"SECRET_KEY 가 먼저 + OIDC 1개 → OIDC", []syncCfg{key, oidc("oidc")}, "oidc", ""},
		{"비활성·다른 계정의 OIDC 는 제외", []syncCfg{inactive, other, oidc("oidc")}, "oidc", ""},
		{"Config 없음 → 400", nil, "", "0 active aws OIDC"},
		{"SAML 만 있음 → 400", []syncCfg{saml}, "", "0 active aws OIDC"},
		{"SECRET_KEY 만 있음 → 400", []syncCfg{key}, "", "0 active aws OIDC"},
		{"OIDC 2개 → 400", []syncCfg{oidc("oidc-a"), oidc("oidc-b")}, "", "2 active aws OIDC"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, db, api, account, used := newSyncFixture(t, tc.cfgs)
			api.addPolicy("ReadOnlyAccess", docTestManagedArn, "%7B%7D", 1)
			p := &model.CspPolicy{Name: "ReadOnlyAccess", CspAccountID: account.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: docTestManagedArn}
			require.NoError(t, db.Create(p).Error)

			doc, err := svc.GetPolicyDocument(context.Background(), p.ID)
			if tc.want == "" {
				requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
				assert.ErrorContains(t, err, tc.msg)
				assert.Empty(t, *used, "400 이면 자격증명을 발급하지 않는다")
				assert.Empty(t, api.calls)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, map[string]interface{}{}, doc)
			assert.Equal(t, []string{tc.want}, *used)
		})
	}
}

// 기본 버전을 읽고 DB 에 저장하지 않는다 (기존 동작)
func TestGetPolicyDocument_ReadsDefaultVersionWithoutSaving(t *testing.T) {
	svc, db, api, account, _ := newSyncFixture(t, []syncCfg{{name: "oidc", method: model.AuthMethodOIDC, roleArn: docTestRoleArn}})
	api.addPolicy("mciam-a", docTestCustomArn, url.PathEscape(`{"Version":"v1"}`), 1)
	stored := api.policies[docTestCustomArn]
	stored.addVersion(url.PathEscape(`{"Version":"v2"}`), true)
	stored.addVersion(url.PathEscape(`{"Version":"v3"}`), false) // 기본이 아닌 최신 버전은 읽지 않는다
	p := &model.CspPolicy{Name: "mciam-a", CspAccountID: account.ID, PolicyType: model.PolicyTypeCustom, PolicyArn: docTestCustomArn}
	require.NoError(t, db.Create(p).Error)
	var before model.CspPolicy
	require.NoError(t, db.First(&before, p.ID).Error)

	doc, err := svc.GetPolicyDocument(context.Background(), p.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"Version": "v2"}, doc)
	require.Len(t, api.calls, 2)
	assert.Equal(t, "getPolicy:"+docTestCustomArn, api.calls[0])
	assert.True(t, strings.HasPrefix(api.calls[1], "getPolicyVersion:"+docTestCustomArn+":"), api.calls[1])
	var after model.CspPolicy
	require.NoError(t, db.First(&after, p.ID).Error)
	assert.Equal(t, before, after, "조회는 DB 를 바꾸지 않는다")
}

// AWS 에서 읽지 않는 경우는 Config 가 잘못돼 있어도 영향이 없다
func TestGetPolicyDocument_WithoutAwsIgnoresConfigs(t *testing.T) {
	doc := s3Doc()
	cfgSets := map[string][]syncCfg{
		"Config 없음": nil,
		"SAML 만":    {{name: "saml", method: model.AuthMethodSAML}},
		"OIDC 2개":   {{name: "a", method: model.AuthMethodOIDC, roleArn: docTestRoleArn}, {name: "b", method: model.AuthMethodOIDC, roleArn: docTestRoleArn}},
	}
	for name, cfgs := range cfgSets {
		t.Run(name, func(t *testing.T) {
			svc, db, api, account, used := newSyncFixture(t, cfgs)
			gcp := &model.CspAccount{Name: "gcp", CspType: "gcp", AccountInfo: map[string]string{"project_id": "p"}}
			require.NoError(t, db.Create(gcp).Error)
			get := func(p *model.CspPolicy) (map[string]interface{}, error) {
				require.NoError(t, db.Create(p).Error)
				return svc.GetPolicyDocument(context.Background(), p.ID)
			}

			for _, typ := range []model.PolicyType{model.PolicyTypeManaged, model.PolicyTypeCustom, model.PolicyTypeInline} {
				arn := ""
				if typ != model.PolicyTypeInline {
					arn = docTestCustomArn
				}
				got, err := get(&model.CspPolicy{Name: "stored-" + string(typ), CspAccountID: account.ID, PolicyType: typ, PolicyArn: arn, PolicyDoc: doc})
				require.NoError(t, err, typ)
				assert.Equal(t, doc, got, typ)
			}
			for _, p := range []*model.CspPolicy{
				{Name: "no-arn", CspAccountID: account.ID, PolicyType: model.PolicyTypeCustom},
				{Name: "inline", CspAccountID: account.ID, PolicyType: model.PolicyTypeInline},
				{Name: "gcp", CspAccountID: gcp.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: "roles/viewer"},
			} {
				_, err := get(p)
				requireBindingError(t, err, http.StatusNotFound, "not_found")
			}
			assert.Empty(t, *used)
			assert.Empty(t, api.calls, "AWS 호출 0회")
		})
	}
}

// 같은 정책은 DB 에서 읽든 AWS 에서 읽든 응답이 같다. '+' 는 인코딩되어 오든 그대로 오든 유지된다
func TestGetPolicyDocument_AwsDocumentMatchesStored(t *testing.T) {
	const text = `{"Version":"2012-10-17","Id":"문서-1","Statement":[
		{"Sid":"한글+설명","Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/a+b 100%/${aws:username}/*",
		 "Condition":{"StringLike":{"aws:PrincipalTag/team":["a+b","c%2Bd"]},"Bool":{"aws:SecureTransport":"true"},"NumericLessThan":{"s3:max-keys":10}}},
		{"Effect":"Deny","NotAction":["iam:*","sts:*"],"NotResource":["*"]}]}`
	var stored map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(text), &stored))
	strict := strings.ReplaceAll(url.QueryEscape(text), "+", "%20") // RFC 3986: 공백 %20, '+' 는 %2B
	encodings := map[string]string{
		"+ 를 %2B 로 인코딩": strict,
		"+ 를 인코딩하지 않음":  strings.ReplaceAll(strict, "%2B", "+"),
	}
	for name, raw := range encodings {
		t.Run(name, func(t *testing.T) {
			svc, db, api, account, _ := newSyncFixture(t, []syncCfg{{name: "oidc", method: model.AuthMethodOIDC, roleArn: docTestRoleArn}})
			api.addPolicy("mciam-a", docTestCustomArn, raw, 1)
			inDB := &model.CspPolicy{Name: "stored", CspAccountID: account.ID, PolicyType: model.PolicyTypeInline, PolicyDoc: stored}
			inAws := &model.CspPolicy{Name: "mciam-a", CspAccountID: account.ID, PolicyType: model.PolicyTypeCustom, PolicyArn: docTestCustomArn}
			require.NoError(t, db.Create(inDB).Error)
			require.NoError(t, db.Create(inAws).Error)
			var before, after []model.CspPolicy
			require.NoError(t, db.Order("id").Find(&before).Error)

			fromDB, err := svc.GetPolicyDocument(context.Background(), inDB.ID)
			require.NoError(t, err)
			fromAws, err := svc.GetPolicyDocument(context.Background(), inAws.ID)
			require.NoError(t, err)

			assert.Equal(t, fromDB, fromAws)
			body, err := json.Marshal(fromAws)
			require.NoError(t, err)
			assert.JSONEq(t, text, string(body), "필드와 문자열·배열 형태가 그대로다")
			require.NoError(t, db.Order("id").Find(&after).Error)
			assert.Equal(t, before, after, "조회는 DB 를 바꾸지 않는다")
		})
	}
}

// 정책의 계정이 없으면 panic 대신 400 (정책 생성·sync 와 같은 응답)
func TestGetPolicyDocument_AccountNotFound(t *testing.T) {
	svc, db, api, _, used := newSyncFixture(t, nil)
	p := &model.CspPolicy{Name: "orphan", CspAccountID: 9999, PolicyType: model.PolicyTypeManaged, PolicyArn: docTestManagedArn}
	require.NoError(t, db.Create(p).Error)
	_, err := svc.GetPolicyDocument(context.Background(), p.ID)
	requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
	assert.ErrorContains(t, err, "CSP account not found with ID: 9999")
	assert.Empty(t, *used)
	assert.Empty(t, api.calls)
}

func setAwsDoc(raw string) func(*CspPolicyService, *fakeAwsPolicyAPI) {
	return func(_ *CspPolicyService, api *fakeAwsPolicyAPI) {
		for v := range api.policies[docTestManagedArn].docs {
			api.policies[docTestManagedArn].docs[v] = raw
		}
	}
}

func TestGetPolicyDocument_AwsErrors(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(svc *CspPolicyService, api *fakeAwsPolicyAPI)
		status int
		code   string
	}{
		{"assume 실패 → 502", func(svc *CspPolicyService, _ *fakeAwsPolicyAPI) {
			svc.awsPolicyClient = func(*model.CspIdpConfig) (awsPolicyAPI, error) { return nil, awsDenied }
		}, http.StatusBadGateway, "csp_error"},
		{"GetPolicy NoSuchEntity → 404", func(_ *CspPolicyService, api *fakeAwsPolicyAPI) { api.getPolicyErr = noSuchEntity }, http.StatusNotFound, "not_found"},
		{"GetPolicy 거부 → 502", func(_ *CspPolicyService, api *fakeAwsPolicyAPI) { api.getPolicyErr = awsDenied }, http.StatusBadGateway, "csp_error"},
		{"GetPolicyVersion 거부 → 502", func(_ *CspPolicyService, api *fakeAwsPolicyAPI) { api.getVersionErr = awsDenied }, http.StatusBadGateway, "csp_error"},
		{"GetPolicyVersion NoSuchEntity → 502 (기존 동작)", func(_ *CspPolicyService, api *fakeAwsPolicyAPI) { api.getVersionErr = noSuchEntity }, http.StatusBadGateway, "csp_error"},
		{"문서 없음 → 404", func(_ *CspPolicyService, api *fakeAwsPolicyAPI) {
			api.policies[docTestManagedArn].docs = map[string]string{}
		}, http.StatusNotFound, "not_found"},
		{"디코딩 실패 → 502", setAwsDoc("%7B%ZZ"), http.StatusBadGateway, "csp_error"},
		{"JSON 파싱 실패 → 502", setAwsDoc("%7Bbroken"), http.StatusBadGateway, "csp_error"},
		{"빈 문자열 → 502", setAwsDoc(""), http.StatusBadGateway, "csp_error"},
		{"객체가 아닌 JSON(배열) → 502", setAwsDoc("%5B%5D"), http.StatusBadGateway, "csp_error"},
		{"객체가 아닌 JSON(null) → 502", setAwsDoc("null"), http.StatusBadGateway, "csp_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, db, api, account, _ := newSyncFixture(t, []syncCfg{{name: "oidc", method: model.AuthMethodOIDC, roleArn: docTestRoleArn}})
			api.addPolicy("ReadOnlyAccess", docTestManagedArn, "%7B%7D", 1)
			p := &model.CspPolicy{Name: "ReadOnlyAccess", CspAccountID: account.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: docTestManagedArn}
			require.NoError(t, db.Create(p).Error)
			tc.setup(svc, api)
			_, err := svc.GetPolicyDocument(context.Background(), p.ID)
			requireBindingError(t, err, tc.status, tc.code)
		})
	}
}

type documentHTTPClient struct{ actions, auth []string }

func (c *documentHTTPClient) Do(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, err
	}
	action := form.Get("Action")
	c.actions = append(c.actions, action+":"+form.Get("VersionId"))
	c.auth = append(c.auth, r.Header.Get("Authorization"))
	result := "<Policy><Arn>" + docTestManagedArn + "</Arn><DefaultVersionId>v7</DefaultVersionId></Policy>"
	if action == "GetPolicyVersion" {
		result = "<PolicyVersion><Document>%7B%7D</Document><VersionId>v7</VersionId></PolicyVersion>"
	}
	body := "<" + action + `Response xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><` + action + "Result>" + result + "</" + action + "Result></" + action + "Response>"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/xml"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// 캐시에 유효한 관리용 자격증명이 있으면 assume 없이 그것으로 호출한다.
// cspIdpConfigService 가 nil 이므로 다시 발급하려 하면 테스트가 실패한다. HTTP 는 가짜라 AWS 를 호출하지 않는다
func TestGetPolicyDocument_ReusesManagementCredentialCache(t *testing.T) {
	svc, db, _, account, _ := newSyncFixture(t, []syncCfg{
		{name: "saml", method: model.AuthMethodSAML}, {name: "oidc", method: model.AuthMethodOIDC, roleArn: "arn:aws:iam::111111111111:role/mciam-bug066-cache"}})
	svc.awsPolicyClient = nil
	p := &model.CspPolicy{Name: "ReadOnlyAccess", CspAccountID: account.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: docTestManagedArn}
	require.NoError(t, db.Create(p).Error)
	var cfg model.CspIdpConfig
	require.NoError(t, db.Where("name = ?", "oidc").First(&cfg).Error)

	httpClient := &documentHTTPClient{}
	key := mgmtCredentialKey(&cfg)
	mgmtCredentials.mu.Lock()
	mgmtCredentials.entries[key] = mgmtCredentialEntry{
		cfg:     aws.Config{Region: "ap-northeast-2", Credentials: credentials.NewStaticCredentialsProvider("CACHEDKEY", "secret", "token"), HTTPClient: httpClient},
		expires: time.Now().Add(time.Hour),
	}
	mgmtCredentials.mu.Unlock()
	t.Cleanup(func() {
		mgmtCredentials.mu.Lock()
		delete(mgmtCredentials.entries, key)
		mgmtCredentials.mu.Unlock()
	})

	for i := 0; i < 2; i++ {
		doc, err := svc.GetPolicyDocument(context.Background(), p.ID)
		require.NoError(t, err)
		assert.Equal(t, map[string]interface{}{}, doc)
	}
	assert.Equal(t, []string{"GetPolicy:", "GetPolicyVersion:v7", "GetPolicy:", "GetPolicyVersion:v7"}, httpClient.actions)
	for _, a := range httpClient.auth {
		assert.Contains(t, a, "Credential=CACHEDKEY/")
	}
}
