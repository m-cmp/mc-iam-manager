package service

// IAM-TECH-058 2단계: 관리용 IdP Config 선택(설계 문서 11절)

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// mgmtCfg 테스트용 Config. 방식과 관리용 값, 활성 여부, 계정만 다르다
type mgmtCfg struct {
	name                       string
	saml, partial, off, others bool // SAML, 관리용 값 부족, 비활성, 다른 계정
}

type mgmtFixture struct {
	db      *gorm.DB
	account *model.CspAccount
	other   *model.CspAccount
	ids     map[string]*uint
}

func newMgmtFixture(t *testing.T, cfgs ...mgmtCfg) *mgmtFixture {
	t.Helper()
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.RoleMasterCspRoleMapping{}))
	f := &mgmtFixture{db: db, ids: map[string]*uint{"": nil},
		account: &model.CspAccount{Name: "target", CspType: "aws", IsActive: true, AccountInfo: map[string]string{"account_id": "111111111111"}},
		other:   &model.CspAccount{Name: "other", CspType: "aws", IsActive: true, AccountInfo: map[string]string{"account_id": "222222222222"}}}
	require.NoError(t, db.Create(f.account).Error)
	require.NoError(t, db.Create(f.other).Error)
	for _, c := range cfgs {
		cfg := &model.CspIdpConfig{Name: c.name, CspAccountID: f.account.ID, AuthMethod: model.AuthMethodOIDC, IsActive: true,
			Config: map[string]string{"role_arn": "arn:aws:iam::111111111111:role/mgmt-" + c.name}}
		if c.saml {
			cfg.AuthMethod = model.AuthMethodSAML
			cfg.Config["saml_provider_arn"] = testSamlProvider
			cfg.Config[configKeyManagementSamlClient] = "mgmt-saml"
		}
		if c.partial {
			delete(cfg.Config, "role_arn")
		}
		if c.others {
			cfg.CspAccountID = f.other.ID
		}
		require.NoError(t, db.Create(cfg).Error)
		if c.off {
			require.NoError(t, db.Model(cfg).Update("is_active", false).Error)
		}
		id := cfg.ID
		f.ids[c.name] = &id
	}
	return f
}

func (f *mgmtFixture) role(t *testing.T, name, cfg string) *model.CspRole {
	t.Helper()
	id, ok := f.ids[cfg]
	require.True(t, ok, cfg)
	return seedBindingRole(t, f.db, name, id)
}

func (f *mgmtFixture) attach(t *testing.T, role *model.CspRole, policy *model.CspPolicy, status string) {
	t.Helper()
	require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: role.ID, CspPolicyID: policy.ID, AwsStatus: status}).Error)
}

// policyService 고른 Config 이름을 used 에 남기는 정책 서비스와 AWS 에서 문서를 읽어야 하는 custom 정책
func (f *mgmtFixture) policyService(t *testing.T) (svc *CspPolicyService, policy *model.CspPolicy, api *fakeAwsPolicyAPI, used *[]string) {
	t.Helper()
	svc, api, used = NewCspPolicyService(f.db, nil), &fakeAwsPolicyAPI{}, &[]string{}
	svc.awsPolicyClient = func(cfg *model.CspIdpConfig) (awsPolicyAPI, error) {
		*used = append(*used, cfg.Name)
		return api, nil
	}
	api.addPolicy("mciam-a", docTestCustomArn, "%7B%7D", 1)
	policy = &model.CspPolicy{Name: "mciam-a", CspAccountID: f.account.ID, PolicyType: model.PolicyTypeCustom, PolicyArn: docTestCustomArn}
	require.NoError(t, f.db.Create(policy).Error)
	return svc, policy, api, used
}

var mgmtNewDoc = map[string]interface{}{"Version": "2012-10-17", "Statement": []interface{}{
	map[string]interface{}{"Effect": "Allow", "Action": "s3:GetObject", "Resource": "*"}}}

// 설계 문서 11절의 13가지. read·change 가 빈 값이면 400 이다
func TestPolicyManagementConfig_Table(t *testing.T) {
	a, b, c := mgmtCfg{name: "A"}, mgmtCfg{name: "B"}, mgmtCfg{name: "C"}
	samlA, samlB := mgmtCfg{name: "A", saml: true}, mgmtCfg{name: "B", saml: true}
	partialA, partialB := mgmtCfg{name: "A", saml: true, partial: true}, mgmtCfg{name: "B", saml: true, partial: true}
	offA, offB, offSamlB := mgmtCfg{name: "A", off: true}, mgmtCfg{name: "B", off: true}, mgmtCfg{name: "B", saml: true, off: true}
	cases := []struct {
		name         string
		cfgs         []mgmtCfg
		roles        []string // 관련 Role 의 Config ("" 는 Config 없음)
		read, change string
	}{
		{"1 모두 같은 활성 OIDC A, 다른 OIDC C", []mgmtCfg{a, c}, []string{"A", "A"}, "A", "A"},
		{"2 모두 같은 완전한 SAML A, OIDC C", []mgmtCfg{samlA, c}, []string{"A", "A"}, "A", "A"},
		{"3 모두 같은 불완전한 SAML A, OIDC C", []mgmtCfg{partialA, c}, []string{"A", "A"}, "C", "C"},
		{"3 불완전한 SAML A, OIDC 0개(다른 완전한 SAML 이 있어도)", []mgmtCfg{partialA, samlB}, []string{"A"}, "", ""},
		{"3 불완전한 SAML A, OIDC 2개", []mgmtCfg{partialA, b, c}, []string{"A"}, "", ""},
		{"4 OIDC A + 완전한 SAML B", []mgmtCfg{a, samlB}, []string{"A", "B"}, "A", "A"},
		{"5 OIDC A + OIDC B", []mgmtCfg{a, b}, []string{"A", "B"}, "", ""},
		{"6 완전한 SAML A + 완전한 SAML B", []mgmtCfg{samlA, samlB}, []string{"A", "B"}, "", ""},
		{"7 완전한 SAML A + 불완전한 SAML B", []mgmtCfg{samlA, partialB}, []string{"A", "B"}, "A", "A"},
		{"8 모두 같은 비활성 A, OIDC C", []mgmtCfg{offA, c}, []string{"A", "A"}, "C", ""},
		{"9 OIDC A + 비활성 OIDC B", []mgmtCfg{a, offB}, []string{"A", "B"}, "A", ""},
		{"10 OIDC A + 비활성 SAML B", []mgmtCfg{a, offSamlB}, []string{"A", "B"}, "A", ""},
		{"11 완전한 SAML A + 비활성 OIDC B", []mgmtCfg{samlA, offB}, []string{"A", "B"}, "A", ""},
		{"12 일부 Role 에 Config 없음 + OIDC A", []mgmtCfg{a}, []string{"", "A"}, "A", "A"},
		{"12 일부 Role 에 Config 없음 + OIDC A, 다른 OIDC C", []mgmtCfg{a, c}, []string{"A", ""}, "", ""},
		{"13 관련 Role 없음, OIDC 1개", []mgmtCfg{a, samlB}, nil, "A", "A"},
		{"13 관련 Role 없음, SAML 1개", []mgmtCfg{samlA}, nil, "A", "A"},
		{"13 관련 Role 없음, 비활성·다른 계정은 세지 않음", []mgmtCfg{offA, samlB, {name: "X", others: true}}, nil, "B", "B"},
		{"13 관련 Role 없음, SAML 2개", []mgmtCfg{samlA, samlB}, nil, "", ""},
		{"13 관련 Role 없음, Config 없음", nil, nil, "", ""},
	}
	for _, tc := range cases {
		for _, change := range []bool{false, true} {
			op, want := "조회", tc.read
			if change {
				op, want = "문서 수정", tc.change
			}
			// 순서가 달라도 결과가 같다
			for _, reverse := range []bool{false, true} {
				t.Run(tc.name+"/"+op+map[bool]string{true: "/역순"}[reverse], func(t *testing.T) {
					f := newMgmtFixture(t, tc.cfgs...)
					svc, policy, api, used := f.policyService(t)
					for i := range tc.roles {
						cfg := tc.roles[i]
						if reverse {
							cfg = tc.roles[len(tc.roles)-1-i]
						}
						f.attach(t, f.role(t, "mciam-r"+string(rune('a'+i)), cfg), policy, model.PolicyAwsStatusApplied)
					}
					var err error
					if change {
						_, err = svc.UpdateCspPolicy(policy.ID, &model.UpdateCspPolicyRequest{PolicyDoc: mgmtNewDoc, Description: "new"})
					} else {
						_, err = svc.GetPolicyDocument(context.Background(), policy.ID)
					}
					if want != "" {
						require.NoError(t, err)
						assert.Equal(t, []string{want}, *used)
						return
					}
					requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
					assert.Empty(t, *used, "400 이면 자격증명을 발급하지 않는다")
					assert.Empty(t, api.calls)
					var stored model.CspPolicy
					require.NoError(t, f.db.First(&stored, policy.ID).Error)
					assert.Empty(t, stored.Description, "400 이면 DB 도 바꾸지 않는다")
				})
			}
		}
	}
}

// failed 연결만 관련 Role 에서 뺀다
func TestPolicyManagementConfig_BindingStatus(t *testing.T) {
	for status, change := range map[string]string{model.PolicyAwsStatusFailed: "A", model.PolicyAwsStatusApplied: "", model.PolicyAwsStatusDetachFailed: "", "": ""} {
		t.Run("상태="+status, func(t *testing.T) {
			f := newMgmtFixture(t, mgmtCfg{name: "A"}, mgmtCfg{name: "B", off: true})
			svc, policy, _, used := f.policyService(t)
			f.attach(t, f.role(t, "mciam-a", "A"), policy, model.PolicyAwsStatusApplied)
			f.attach(t, f.role(t, "mciam-b", "B"), policy, status)
			_, err := svc.UpdateCspPolicy(policy.ID, &model.UpdateCspPolicyRequest{PolicyDoc: mgmtNewDoc})
			if change == "" {
				requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
				assert.Contains(t, err.Error(), "inactive")
				assert.Empty(t, *used)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{change}, *used)
		})
	}
}

// 다른 계정의 Config 는 고르지 않는다. 삭제된 Config·Role 은 Config 없음으로 보고, DB 조회 오류는 자동 선택하지 않는다
func TestPolicyManagementConfig_OtherAccountMissingAndDBErrors(t *testing.T) {
	run := func(t *testing.T, prepare func(*testing.T, *mgmtFixture, *model.CspPolicy)) (errs [2]error, used *[]string) {
		for i, change := range []bool{false, true} {
			f := newMgmtFixture(t, mgmtCfg{name: "A"}, mgmtCfg{name: "X", others: true})
			svc, policy, _, u := f.policyService(t)
			prepare(t, f, policy)
			if change {
				_, errs[i] = svc.UpdateCspPolicy(policy.ID, &model.UpdateCspPolicyRequest{PolicyDoc: mgmtNewDoc})
			} else {
				_, errs[i] = svc.GetPolicyDocument(context.Background(), policy.ID)
			}
			if used == nil {
				used = u
			} else {
				*used = append(*used, *u...)
			}
		}
		return errs, used
	}
	t.Run("다른 계정의 Config", func(t *testing.T) {
		errs, used := run(t, func(t *testing.T, f *mgmtFixture, p *model.CspPolicy) {
			f.attach(t, f.role(t, "mciam-a", "A"), p, model.PolicyAwsStatusApplied)
			f.attach(t, f.role(t, "mciam-x", "X"), p, model.PolicyAwsStatusApplied)
		})
		for _, err := range errs {
			requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
			assert.Contains(t, err.Error(), "belongs to CSP account")
		}
		assert.Empty(t, *used)
	})
	// 삭제된 Config 나 Role 을 빼고 남은 Config 로 정하지 않는다 (OIDC 가 2개면 자동 선택할 수 없다)
	for _, gone := range []string{"Config", "Role"} {
		t.Run("OIDC 2개에서 삭제된 "+gone, func(t *testing.T) {
			for _, change := range []bool{false, true} {
				f := newMgmtFixture(t, mgmtCfg{name: "A"}, mgmtCfg{name: "C"})
				svc, policy, _, used := f.policyService(t)
				f.attach(t, f.role(t, "mciam-a", "A"), policy, model.PolicyAwsStatusApplied)
				if gone == "Config" {
					missing := uint(9999)
					f.ids["gone"] = &missing
					f.attach(t, f.role(t, "mciam-gone", "gone"), policy, model.PolicyAwsStatusApplied)
				} else {
					f.attach(t, &model.CspRole{ID: 8888}, policy, model.PolicyAwsStatusApplied)
				}
				var err error
				if change {
					_, err = svc.UpdateCspPolicy(policy.ID, &model.UpdateCspPolicyRequest{PolicyDoc: mgmtNewDoc})
				} else {
					_, err = svc.GetPolicyDocument(context.Background(), policy.ID)
				}
				requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
				assert.Empty(t, *used)
			}
		})
	}
	t.Run("삭제된 Config 와 Role", func(t *testing.T) {
		missing := uint(9999)
		errs, used := run(t, func(t *testing.T, f *mgmtFixture, p *model.CspPolicy) {
			f.ids["gone"] = &missing
			f.attach(t, f.role(t, "mciam-gone", "gone"), p, model.PolicyAwsStatusApplied)
			f.attach(t, &model.CspRole{ID: 8888}, p, model.PolicyAwsStatusApplied)
		})
		assert.NoError(t, errs[0])
		assert.NoError(t, errs[1])
		assert.Equal(t, []string{"A", "A"}, *used)
	})
	for _, table := range []string{"mcmp_csp_role_policy_mappings", "mcmp_role_csp_roles", "mcmp_csp_idp_configs"} {
		t.Run("조회 오류: "+table, func(t *testing.T) {
			errs, used := run(t, func(t *testing.T, f *mgmtFixture, p *model.CspPolicy) {
				f.attach(t, f.role(t, "mciam-a", "A"), p, model.PolicyAwsStatusApplied)
				failFirstQuery(t, f.db, table)
			})
			for _, err := range errs {
				requireBindingError(t, err, http.StatusInternalServerError, "db_error")
			}
			assert.Empty(t, *used)
		})
	}
}

// failQueries table 조회를 실패시킨다
func failQueries(t *testing.T, db *gorm.DB, table string) {
	t.Helper()
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_"+table, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}))
}

// failFirstQuery table 의 첫 조회만 실패시킨다. 오류를 무시하고 자동 선택하면 다음 조회가 성공해 드러난다
func failFirstQuery(t *testing.T, db *gorm.DB, table string) {
	t.Helper()
	failed := false
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_first_"+table, func(tx *gorm.DB) {
		if !failed && tx.Statement.Table == table {
			failed = true
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}))
}

// 고른 SAML Config 로 자격증명을 발급하거나 AWS 를 호출하다 실패해도 OIDC 로 바꾸지 않는다
func TestPolicyManagementConfig_NoFallbackAfterFailure(t *testing.T) {
	for _, failAt := range []string{"자격증명", "AWS 호출"} {
		for _, change := range []bool{false, true} {
			t.Run(failAt+map[bool]string{false: "/조회", true: "/문서 수정"}[change], func(t *testing.T) {
				f := newMgmtFixture(t, mgmtCfg{name: "A", saml: true}, mgmtCfg{name: "C"})
				svc, policy, api, used := f.policyService(t)
				f.attach(t, f.role(t, "mciam-a", "A"), policy, model.PolicyAwsStatusApplied)
				api.policies = nil // AWS 호출은 실패한다
				if failAt == "자격증명" {
					svc.awsPolicyClient = func(cfg *model.CspIdpConfig) (awsPolicyAPI, error) {
						*used = append(*used, cfg.Name)
						return nil, errors.New("assume failed")
					}
				}
				var err error
				if change {
					_, err = svc.UpdateCspPolicy(policy.ID, &model.UpdateCspPolicyRequest{PolicyDoc: mgmtNewDoc})
				} else {
					_, err = svc.GetPolicyDocument(context.Background(), policy.ID)
				}
				require.Error(t, err)
				assert.Equal(t, []string{"A"}, *used)
			})
		}
	}
}

// 관련 Role 이 없는 작업은 계정 단위로 자동 선택한다
func TestAccountManagementConfig_SyncCreateDelete(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfgs []mgmtCfg
		want string
	}{
		{"SAML 만 1개", []mgmtCfg{{name: "S", saml: true}}, "S"},
		{"OIDC 1개 + SAML 1개", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, "O"},
		{"불완전한 SAML 만", []mgmtCfg{{name: "S", saml: true, partial: true}}, ""},
		{"SAML 2개", []mgmtCfg{{name: "S", saml: true}, {name: "T", saml: true}}, ""},
		{"OIDC 2개 + SAML 1개", []mgmtCfg{{name: "O"}, {name: "P"}, {name: "S", saml: true}}, ""},
		{"다른 계정의 SAML 만", []mgmtCfg{{name: "S", saml: true, others: true}}, ""},
	} {
		ops := map[string]func(*CspPolicyService, *mgmtFixture, *model.CspPolicy) error{
			"sync": func(s *CspPolicyService, f *mgmtFixture, _ *model.CspPolicy) error {
				_, err := s.SyncPoliciesFromCloud(context.Background(), &model.SyncPoliciesRequest{CspAccountID: f.account.ID})
				return err
			},
			"create": func(s *CspPolicyService, f *mgmtFixture, _ *model.CspPolicy) error {
				_, err := s.CreateCspPolicy(&model.CreateCspPolicyRequest{Name: "new", CspAccountID: f.account.ID, PolicyType: model.PolicyTypeCustom, PolicyDoc: mgmtNewDoc})
				return err
			},
			"delete": func(s *CspPolicyService, _ *mgmtFixture, p *model.CspPolicy) error { return s.DeleteCspPolicy(p.ID) },
		}
		for op, call := range ops {
			t.Run(tc.name+"/"+op, func(t *testing.T) {
				f := newMgmtFixture(t, tc.cfgs...)
				svc, policy, api, used := f.policyService(t)
				api.policies[docTestCustomArn].attachments = 0
				err := call(svc, f, policy)
				if tc.want == "" {
					requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
					assert.Empty(t, *used)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, []string{tc.want}, *used)
			})
		}
	}
}

// Role 하나를 다루는 작업(정책 연결·해제, Role 삭제)과 Role 생성·신뢰 정책
func TestRoleManagementConfig_Rules(t *testing.T) {
	const bad = ""
	for _, tc := range []struct {
		name                  string
		cfgs                  []mgmtCfg
		own                   string
		grant, cleanup, trust string // trust 는 managementConfigFor(비활성은 호출하기 전에 거절). 소속 Config 가 없으면 보지 않는다
	}{
		{"완전한 SAML", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, "S", "S", "S", "S"},
		{"OIDC 가 여러 개여도 소속 OIDC", []mgmtCfg{{name: "O"}, {name: "P"}}, "O", "O", "O", "O"},
		{"불완전한 SAML + OIDC 1개", []mgmtCfg{{name: "S", saml: true, partial: true}, {name: "O"}}, "S", "O", "O", "O"},
		{"불완전한 SAML + 다른 완전한 SAML", []mgmtCfg{{name: "S", saml: true, partial: true}, {name: "T", saml: true}}, "S", bad, bad, bad},
		{"role_arn 없는 OIDC + 완전한 SAML", []mgmtCfg{{name: "O", partial: true}, {name: "S", saml: true}}, "O", bad, bad, bad},
		{"비활성 + SAML 만", []mgmtCfg{{name: "O", off: true}, {name: "S", saml: true}}, "O", bad, "S", "S"},
		{"비활성 SAML + OIDC", []mgmtCfg{{name: "S", saml: true, off: true}, {name: "O"}}, "S", bad, "O", "O"},
		{"Config 없음 + OIDC 1개", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, "", "O", "O", ""},
		{"Config·계정 없음이면 SAML 은 고르지 않음", []mgmtCfg{{name: "S", saml: true}}, "", bad, bad, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMgmtFixture(t, tc.cfgs...)
			svc := NewCspPolicyService(f.db, nil)
			role := f.role(t, "mciam-a", tc.own)
			for want, grant := range map[string]bool{"g:" + tc.grant: true, "c:" + tc.cleanup: false} {
				got, err := svc.resolveBindingIdpConfig(role, grant)
				if want[2:] == bad {
					requireBindingError(t, err, http.StatusBadRequest, "invalid_request")
					continue
				}
				require.NoError(t, err)
				assert.Equal(t, want[2:], got.Name, "grant=%t", grant)
			}
			if role.CspIdpConfigID == nil {
				return
			}
			cfg, err := svc.cspIdpConfigRepo.GetByID(*role.CspIdpConfigID)
			require.NoError(t, err)
			got, err := managementConfigFor(svc.cspIdpConfigRepo, cfg)
			if tc.trust == bad {
				assert.True(t, IsCspRoleRequestError(err), "%v", err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.trust, got.Name)
		})
	}

	t.Run("계정을 알고 Config 가 없으면 그 계정의 SAML 1개", func(t *testing.T) {
		f := newMgmtFixture(t, mgmtCfg{name: "S", saml: true}, mgmtCfg{name: "X", others: true})
		svc := NewCspPolicyService(f.db, nil)
		role := f.role(t, "mciam-a", "")
		role.CspAccountID = &f.account.ID
		got, err := svc.resolveBindingIdpConfig(role, true)
		require.NoError(t, err)
		assert.Equal(t, "S", got.Name)
	})
}

// 신뢰 정책: Config 를 정할 수 없으면 400, 소속 Config 조회 오류는 "없음"으로 보지 않는다.
// 소속 Config 가 없으면 기대값을 만든 SAML Config 가 아니라 계정 단위 자동 선택(OIDC 1개)을 쓴다
func TestTrustManagementConfig(t *testing.T) {
	newService := func(f *mgmtFixture) (*CspRoleService, *[]string) {
		svc, used := NewCspRoleService(f.db, &mockKeycloakService{}), &[]string{}
		api := newFakeAwsRoleAPI()
		api.roles["mciam-a"] = fakeAwsRole("mciam-a", "{}")
		svc.awsRoleClient = func(cfg *model.CspIdpConfig) (awsRoleAPI, error) {
			picked, err := managementConfigFor(svc.cspIdpConfigRepo, cfg)
			if err != nil {
				return nil, err
			}
			*used = append(*used, picked.Name)
			return api, nil
		}
		return svc, used
	}
	t.Run("소속 SAML", func(t *testing.T) {
		f := newMgmtFixture(t, mgmtCfg{name: "S", saml: true}, mgmtCfg{name: "O"})
		svc, used := newService(f)
		svc.VerifyTargetTrustPolicy(context.Background(), f.role(t, "mciam-a", "S"))
		assert.Equal(t, []string{"S"}, *used)
	})
	t.Run("소속 Config 없음", func(t *testing.T) {
		f := newMgmtFixture(t, mgmtCfg{name: "S", saml: true}, mgmtCfg{name: "O"})
		svc, used := newService(f)
		role := f.role(t, "mciam-a", "")
		require.NoError(t, f.db.Model(role).Update("csp_account_id", f.account.ID).Error)
		role.CspAccountID = &f.account.ID
		svc.VerifyTargetTrustPolicy(context.Background(), role, string(model.AuthMethodSAML))
		assert.Equal(t, []string{"O"}, *used)
	})
	t.Run("sync: 정할 수 없으면 400", func(t *testing.T) {
		f := newMgmtFixture(t, mgmtCfg{name: "S", saml: true, partial: true})
		require.NoError(t, f.db.Model(&model.CspIdpConfig{}).Where("id = ?", *f.ids["S"]).
			Update("config", `{"saml_provider_arn":"`+testSamlProvider+`"}`).Error)
		svc, used := newService(f)
		_, err := svc.SyncTargetRoleTrustPolicy(context.Background(), f.role(t, "mciam-a", "S").ID, nil)
		requireTrustSyncError(t, err, http.StatusBadRequest, "invalid_request")
		assert.Empty(t, *used)
	})
	for name, call := range map[string]func(*testing.T, *CspRoleService, *model.CspRole){
		"sync": func(t *testing.T, svc *CspRoleService, role *model.CspRole) {
			_, err := svc.SyncTargetRoleTrustPolicy(context.Background(), role.ID, nil)
			requireTrustSyncError(t, err, http.StatusInternalServerError, "db_error")
		},
		"판정": func(t *testing.T, svc *CspRoleService, role *model.CspRole) {
			assert.Equal(t, model.TrustPolicyError, svc.VerifyTargetTrustPolicy(context.Background(), role, string(model.AuthMethodOIDC)).Status)
		},
		"provider 확인": func(t *testing.T, svc *CspRoleService, role *model.CspRole) {
			_, err := svc.VerifyTargetProvider(context.Background(), role, string(model.AuthMethodSAML))
			assert.ErrorContains(t, err, "failed to get IdP config")
		},
	} {
		t.Run("소속 Config 조회만 실패: "+name, func(t *testing.T) {
			f := newMgmtFixture(t, mgmtCfg{name: "S", saml: true}, mgmtCfg{name: "O"})
			svc, used := newService(f)
			role := f.role(t, "mciam-a", "S")
			require.NoError(t, f.db.Model(role).Update("csp_account_id", f.account.ID).Error)
			role.CspAccountID = &f.account.ID
			// sync 는 관리용 Role 확인에서 Config 목록을 먼저 조회하므로, id 로 하나만 찾는 조회를 실패시킨다
			failed := false
			require.NoError(t, f.db.Callback().Query().Before("gorm:query").Register("test:fail_config_by_id", func(tx *gorm.DB) {
				if _, one := tx.Statement.Dest.(*model.CspIdpConfig); one && !failed {
					failed = true
					_ = tx.AddError(errors.New("injected query failure"))
				}
			}))
			call(t, svc, role)
			assert.True(t, failed)
			assert.Empty(t, *used, "조회 오류를 Config 없음으로 보고 자동 선택하지 않는다")
		})
	}
}

// AWS Role 조회: 이 계정에 등록된 같은 이름의 Role 의 Config 를 쓰고, 정할 수 없으면 자동 선택한다
func TestGetAwsRoleView_ConfigSelection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cfgs  []mgmtCfg
		setup func(*testing.T, *mgmtFixture)
		want  string
	}{
		{"등록된 Role 의 SAML", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, func(t *testing.T, f *mgmtFixture) { f.role(t, "mciam-v", "S") }, "S"},
		{"OIDC 2개여도 등록된 Role 의 OIDC", []mgmtCfg{{name: "O"}, {name: "P"}}, func(t *testing.T, f *mgmtFixture) { f.role(t, "mciam-v", "P") }, "P"},
		{"비활성이면 자동 선택(읽기)", []mgmtCfg{{name: "P", off: true}, {name: "O"}}, func(t *testing.T, f *mgmtFixture) { f.role(t, "mciam-v", "P") }, "O"},
		{"다른 계정의 같은 이름은 보지 않음", []mgmtCfg{{name: "O"}, {name: "X", others: true}}, func(t *testing.T, f *mgmtFixture) {
			r := f.role(t, "mciam-v", "X")
			require.NoError(t, f.db.Model(r).Update("csp_account_id", f.other.ID).Error)
		}, "O"},
		{"계정이 빈 Role 도 Config 가 다른 계정이면 보지 않음", []mgmtCfg{{name: "O"}, {name: "X", others: true}}, func(t *testing.T, f *mgmtFixture) { f.role(t, "mciam-v", "X") }, "O"},
		{"이름이 다른 등록 Role 은 보지 않음", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, func(t *testing.T, f *mgmtFixture) {
			r := f.role(t, "mciam-other", "S")
			require.NoError(t, f.db.Model(r).Update("csp_account_id", f.account.ID).Error)
		}, "O"},
		{"이름은 저장된 ARN 에서 얻음", []mgmtCfg{{name: "S", saml: true}, {name: "O"}}, func(t *testing.T, f *mgmtFixture) {
			r := f.role(t, "mciam-v", "S")
			require.NoError(t, f.db.Model(r).Update("name", "renamed").Error)
		}, "S"},
		{"등록되지 않음 + SAML 1개", []mgmtCfg{{name: "S", saml: true}}, func(*testing.T, *mgmtFixture) {}, "S"},
		{"등록되지 않음 + OIDC 2개", []mgmtCfg{{name: "O"}, {name: "P"}}, func(*testing.T, *mgmtFixture) {}, ""},
		{"Role 의 계정과 Config 의 계정이 다름", []mgmtCfg{{name: "O"}, {name: "X", others: true}}, func(t *testing.T, f *mgmtFixture) {
			r := f.role(t, "mciam-v", "X")
			require.NoError(t, f.db.Model(r).Update("csp_account_id", f.account.ID).Error)
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMgmtFixture(t, tc.cfgs...)
			tc.setup(t, f)
			svc := NewCspRoleService(f.db, &mockKeycloakService{})
			api := newFakeAwsRoleAPI()
			api.roles["mciam-v"] = fakeAwsRole("mciam-v", oidcOkDoc)
			var used []string
			svc.awsRoleClient = func(cfg *model.CspIdpConfig) (awsRoleAPI, error) {
				used = append(used, cfg.Name)
				return api, nil
			}
			_, err := svc.GetAwsRoleView(context.Background(), f.account.ID, "mciam-v")
			if tc.want == "" {
				requireTrustSyncError(t, err, http.StatusBadRequest, "invalid_request")
				assert.Empty(t, used)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{tc.want}, used)
		})
	}
	t.Run("조회 오류는 자동 선택하지 않음", func(t *testing.T) {
		f := newMgmtFixture(t, mgmtCfg{name: "O"})
		svc := NewCspRoleService(f.db, &mockKeycloakService{})
		failQueries(t, f.db, "mcmp_role_csp_roles")
		_, err := svc.GetAwsRoleView(context.Background(), f.account.ID, "mciam-v")
		requireTrustSyncError(t, err, http.StatusInternalServerError, "db_error")
	})
}
