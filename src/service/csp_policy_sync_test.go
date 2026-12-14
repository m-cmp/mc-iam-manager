package service

// IAM-BUG-061: 정책 sync 는 계정의 활성 OIDC Config 1개로 AWS 를 호출하고 관리용 자격증명 캐시를 재사용한다

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type syncCfg struct {
	name     string
	method   model.AuthMethodType
	roleArn  string
	inactive bool
	other    bool // 다른 계정의 Config
}

// newSyncFixture 계정 1개(+다른 계정 1개)에 cfgs 를 순서대로 만든다. used 에는 AWS 호출에 쓴 Config 이름이 쌓인다
func newSyncFixture(t *testing.T, cfgs []syncCfg) (svc *CspPolicyService, db *gorm.DB, api *fakeAwsPolicyAPI, account *model.CspAccount, used *[]string) {
	t.Helper()
	db = setupTestDB(t)
	account = &model.CspAccount{Name: "target", CspType: "aws", AccountInfo: map[string]string{"account_id": "111111111111"}}
	require.NoError(t, db.Create(account).Error)
	otherAccount := &model.CspAccount{Name: "other", CspType: "aws", AccountInfo: map[string]string{"account_id": "222222222222"}}
	require.NoError(t, db.Create(otherAccount).Error)
	for _, c := range cfgs {
		cfg := &model.CspIdpConfig{Name: c.name, CspAccountID: account.ID, AuthMethod: c.method, IsActive: true, Config: map[string]string{}}
		if c.roleArn != "" {
			cfg.Config["role_arn"] = c.roleArn
		}
		if c.other {
			cfg.CspAccountID = otherAccount.ID
		}
		require.NoError(t, db.Create(cfg).Error)
		if c.inactive {
			// gorm 은 bool zero value 를 default:true 로 덮어쓰므로 생성 후 따로 끈다
			require.NoError(t, db.Model(cfg).Update("is_active", false).Error)
		}
	}
	svc, api, used = NewCspPolicyService(db, nil), &fakeAwsPolicyAPI{}, &[]string{}
	svc.awsPolicyClient = func(cfg *model.CspIdpConfig) (awsPolicyAPI, error) {
		*used = append(*used, cfg.Name)
		return api, nil
	}
	return svc, db, api, account, used
}

func TestSyncPolicies_ConfigSelection(t *testing.T) {
	const role = "arn:aws:iam::111111111111:role/mciam-admin"
	oidc := func(name string) syncCfg { return syncCfg{name: name, method: model.AuthMethodOIDC, roleArn: role} }
	saml := syncCfg{name: "saml", method: model.AuthMethodSAML}
	inactive, other := oidc("oidc-inactive"), oidc("oidc-other")
	inactive.inactive, other.other = true, true

	cases := []struct {
		name string
		cfgs []syncCfg
		want string   // 쓰는 Config (빈 값이면 400)
		msg  []string // 400 메시지에 들어가는 안내
	}{
		{"SAML 이 먼저 + OIDC 1개 → OIDC", []syncCfg{saml, oidc("oidc")}, "oidc", nil},
		{"role_arn 이 있는 SAML 이 먼저 + OIDC 1개 → OIDC", []syncCfg{{name: "saml-arn", method: model.AuthMethodSAML, roleArn: role}, oidc("oidc")}, "oidc", nil},
		{"SECRET_KEY 가 먼저 + OIDC 1개 → OIDC", []syncCfg{{name: "key", method: model.AuthMethodSecretKey, roleArn: role}, oidc("oidc")}, "oidc", nil},
		{"OIDC 만 1개", []syncCfg{oidc("oidc")}, "oidc", nil},
		{"비활성 OIDC 는 제외", []syncCfg{inactive, oidc("oidc")}, "oidc", nil},
		{"role_arn 없는 OIDC 는 제외", []syncCfg{{name: "oidc-noarn", method: model.AuthMethodOIDC}, oidc("oidc")}, "oidc", nil},
		{"다른 계정의 OIDC 는 제외", []syncCfg{other, oidc("oidc")}, "oidc", nil},
		{"Config 없음 → 400", nil, "", []string{"0 active aws OIDC", "0 active aws SAML", "add or activate one"}},
		{"SAML 만 있음 → 400", []syncCfg{saml}, "", []string{"0 active aws OIDC", "0 active aws SAML", configKeyManagementSamlClient}},
		{"SECRET_KEY 만 있음 → 400", []syncCfg{{name: "key", method: model.AuthMethodSecretKey, roleArn: role}}, "", []string{"0 active aws OIDC"}},
		{"비활성 OIDC 만 있음 → 400", []syncCfg{inactive}, "", []string{"0 active aws OIDC"}},
		{"다른 계정에만 OIDC 가 있음 → 400", []syncCfg{other}, "", []string{"0 active aws OIDC"}},
		{"OIDC 2개 → 400", []syncCfg{oidc("oidc-a"), oidc("oidc-b")}, "", []string{"2 active aws OIDC", "(oidc-a)", "(oidc-b)", "keep only one"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, db, api, account, used := newSyncFixture(t, tc.cfgs)
			got, err := svc.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: account.ID})
			if tc.want != "" {
				require.NoError(t, err)
				assert.Empty(t, got)
				assert.Equal(t, []string{tc.want}, *used)
				assert.Equal(t, []string{"listPolicies:Local:"}, api.calls)
				return
			}
			requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
			for _, m := range tc.msg {
				assert.ErrorContains(t, err, m)
			}
			assert.Empty(t, *used, "400 이면 자격증명을 발급하지 않는다")
			assert.Empty(t, api.calls)
			var n int64
			require.NoError(t, db.Model(&model.CspPolicy{}).Count(&n).Error)
			assert.Zero(t, n)
		})
	}
}

// sync 의 저장 방식은 그대로다: 페이지를 모두 읽고, mciam-* 만 custom 으로, 같은 계정의 같은 ARN 은 갱신한다
func TestSyncPolicies_StoresAsBefore(t *testing.T) {
	svc, db, api, account, _ := newSyncFixture(t, []syncCfg{
		{name: "saml", method: model.AuthMethodSAML}, {name: "oidc", method: model.AuthMethodOIDC, roleArn: "arn:aws:iam::111111111111:role/mciam-admin"}})
	const managed, custom = "arn:aws:iam::aws:policy/ReadOnlyAccess", "arn:aws:iam::111111111111:policy/mciam-a"
	existing := &model.CspPolicy{Name: "old", CspAccountID: account.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: managed, Description: "keep"}
	require.NoError(t, db.Create(existing).Error)
	otherAccountRow := &model.CspPolicy{Name: "other", CspAccountID: account.ID + 1, PolicyType: model.PolicyTypeManaged, PolicyArn: managed}
	require.NoError(t, db.Create(otherAccountRow).Error)
	p := func(name, arn string) iamtypes.Policy {
		return iamtypes.Policy{PolicyName: aws.String(name), Arn: aws.String(arn)}
	}
	api.listPoliciesPages = [][]iamtypes.Policy{
		{p("ReadOnlyAccess", managed), p("CodeBuildPolicy", "arn:aws:iam::111111111111:policy/CodeBuildPolicy")},
		{p("mciam-a", custom)},
	}

	got, err := svc.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: account.ID, PolicyScope: "All"})
	require.NoError(t, err)
	assert.Equal(t, []string{"listPolicies:All:", "listPolicies:All:next"}, api.calls)
	require.Len(t, got, 2)

	var rows []model.CspPolicy
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.Len(t, rows, 3)
	assert.Equal(t, []string{"ReadOnlyAccess", "keep", "other", "mciam-a"}, []string{rows[0].Name, rows[0].Description, rows[1].Name, rows[2].Name})
	assert.Equal(t, model.PolicyTypeCustom, rows[2].PolicyType)
	assert.Equal(t, custom, rows[2].PolicyArn)
	assert.Equal(t, account.ID, rows[2].CspAccountID)
}

func TestSyncPolicies_AwsFailureIs502(t *testing.T) {
	cfgs := []syncCfg{{name: "oidc", method: model.AuthMethodOIDC, roleArn: "arn:aws:iam::111111111111:role/mciam-admin"}}
	t.Run("ListPolicies 실패", func(t *testing.T) {
		svc, _, api, account, _ := newSyncFixture(t, cfgs)
		api.listPoliciesErr = awsDenied
		_, err := svc.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: account.ID})
		requireBindingError(t, err, http.StatusBadGateway, "csp_error")
	})
	t.Run("관리용 Role assume 실패", func(t *testing.T) {
		svc, _, _, account, _ := newSyncFixture(t, cfgs)
		svc.awsPolicyClient = func(*model.CspIdpConfig) (awsPolicyAPI, error) { return nil, awsDenied }
		_, err := svc.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: account.ID})
		requireBindingError(t, err, http.StatusBadGateway, "csp_error")
	})
}

type syncHTTPClient struct{ auth []string }

func (c *syncHTTPClient) Do(r *http.Request) (*http.Response, error) {
	c.auth = append(c.auth, r.Header.Get("Authorization"))
	body := `<ListPoliciesResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><ListPoliciesResult><IsTruncated>false</IsTruncated><Policies/></ListPoliciesResult></ListPoliciesResponse>`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/xml"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// 관리용 자격증명 캐시에 유효한 값이 있으면 assume 없이 그것으로 호출한다.
// cspIdpConfigService 가 nil 이므로 캐시를 쓰지 않고 다시 발급하려 하면 테스트가 실패한다. HTTP 는 가짜라 AWS 를 호출하지 않는다
func TestSyncPolicies_ReusesManagementCredentialCache(t *testing.T) {
	svc, db, _, account, _ := newSyncFixture(t, []syncCfg{
		{name: "saml", method: model.AuthMethodSAML}, {name: "oidc", method: model.AuthMethodOIDC, roleArn: "arn:aws:iam::111111111111:role/mciam-bug061-cache"}})
	svc.awsPolicyClient = nil
	var cfg model.CspIdpConfig
	require.NoError(t, db.Where("name = ?", "oidc").First(&cfg).Error)

	httpClient := &syncHTTPClient{}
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
		_, err := svc.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: account.ID})
		require.NoError(t, err)
	}
	require.Len(t, httpClient.auth, 2)
	for _, a := range httpClient.auth {
		assert.Contains(t, a, "Credential=CACHEDKEY/")
	}
}
