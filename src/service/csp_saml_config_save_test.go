package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IAM-TECH-058 전환 A: IdP Config 를 저장할 때 그 Config 의 사용자용 Role 쌍도 맞춘다

// legacyValues saml_client_id 가 없는 기존 방식 aws SAML Config 값
func legacyValues() map[string]string {
	return map[string]string{"role_arn": testManagementRoleArn, "saml_provider_arn": pairProvider, configKeyManagementSamlClient: defaultManagementSamlClient}
}

func withUserClient(client string) map[string]string {
	v := legacyValues()
	v[configKeyUserSamlClient] = client
	return v
}

// newConfigSaveFixture 기존 방식 Config 와 거기에 속한 매핑된 Role
func newConfigSaveFixture(t *testing.T) (*pairFixture, *CspIdpConfigService, *model.CspRole) {
	t.Helper()
	f := newPairFixture(t)
	f.cfg.Config = legacyValues()
	require.NoError(t, f.db.Save(f.cfg).Error)
	role := f.role(t, "mciam-u1", nil)
	f.mapRole(t, role)
	idp := NewCspIdpConfigService(f.db, &mockKeycloakService{})
	idp.pairSyncer = f.svc
	return f, idp, role
}

func issueReady(t *testing.T, f *pairFixture, roleID uint) error {
	t.Helper()
	role := mustLoad(t, f, roleID)
	client, err := userSamlClientID(role)
	require.NoError(t, err)
	return checkIssuePairReady(role, client, dbIssuePairLookup(f.db))
}

// 수정 전 경로(저장만 하는 UpdateCspIdpConfig): 값을 넣은 직후에는 쌍 기록이 없어 서비스 계정 방식 발급이 400 이다
func TestConfigSave_GapWithoutPairSync(t *testing.T) {
	f, idp, role := newConfigSaveFixture(t)
	_, err := idp.UpdateCspIdpConfig(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
	require.NoError(t, err)
	require.True(t, samlIssueByServiceAccount(mustLoad(t, f, role.ID)), "값을 넣는 순간 새 방식이 켜진다")
	err = issueReady(t, f, role.ID)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrSAMLConfigMissing)
	assert.Zero(t, f.kc.countCalls(""), "쌍은 만들어지지 않는다")
}

func TestConfigSave_SyncsPairs(t *testing.T) {
	t.Run("값을 넣으면 저장 직후 쌍을 만들어 바로 발급할 수 있다", func(t *testing.T) {
		f, idp, role := newConfigSaveFixture(t)
		cfg, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		assert.Equal(t, "user-saml", cfg.Config[configKeyUserSamlClient])
		require.NotNil(t, pairs)
		require.Len(t, pairs.Items, 1)
		assert.Equal(t, model.SamlPairActionCreate, pairs.Items[0].Action)
		assert.Equal(t, model.SamlPairResultApplied, pairs.Items[0].Result)
		assert.Empty(t, pairs.Warnings)
		assert.NoError(t, issueReady(t, f, role.ID))
		assert.Equal(t, 1, f.kc.countCalls("policy user-saml"), "교환 policy 도 읽기로 확인한다")

		// 같은 값으로 다시 저장하거나 다른 키만 바꾸면 실행하지 않는다 (Keycloak 호출 없음)
		before := len(f.kc.calls)
		values := withUserClient("user-saml")
		values["description_note"] = "x"
		_, pairs, err = idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: values, Description: "changed"})
		require.NoError(t, err)
		assert.Nil(t, pairs)
		assert.Len(t, f.kc.calls, before)
	})
	t.Run("사용자용 클라이언트를 바꾸면 새 쌍을 만들고 이전 쌍을 정리한다", func(t *testing.T) {
		f, idp, role := newConfigSaveFixture(t)
		_, _, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("role-saml")})
		require.NoError(t, err)
		require.NotNil(t, pairs)
		actions := map[string]string{}
		for _, it := range pairs.Items {
			actions[it.SamlClientID] = it.Action + "/" + it.Result
		}
		assert.Equal(t, map[string]string{"user-saml": "remove/removed", "role-saml": "create/applied"}, actions)
		exists, _ := f.kc.has("user-saml", issueSamlPair(role))
		assert.False(t, exists)
		exists, assigned := f.kc.has("role-saml", issueSamlPair(role))
		assert.True(t, exists && assigned)
		assert.NoError(t, issueReady(t, f, role.ID))
	})
	t.Run("값을 지우면 실행하지 않고 쌍을 남긴다", func(t *testing.T) {
		f, idp, role := newConfigSaveFixture(t)
		_, _, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		before := len(f.kc.calls)
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: legacyValues()})
		require.NoError(t, err)
		assert.Nil(t, pairs)
		assert.Len(t, f.kc.calls, before)
		exists, _ := f.kc.has("user-saml", issueSamlPair(role))
		assert.True(t, exists)
		assert.Len(t, f.rows(t), 1)
	})
	t.Run("비활성 Config 는 Keycloak 을 부르지 않고, 다시 켜면 맞춘다", func(t *testing.T) {
		f, idp, role := newConfigSaveFixture(t)
		off, on := false, true
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml"), IsActive: &off})
		require.NoError(t, err)
		assert.Nil(t, pairs)
		assert.Zero(t, f.kc.countCalls(""))
		_, pairs, err = idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{IsActive: &on})
		require.NoError(t, err)
		require.NotNil(t, pairs)
		require.Len(t, pairs.Items, 1)
		assert.Equal(t, model.SamlPairResultApplied, pairs.Items[0].Result)
		assert.NoError(t, issueReady(t, f, role.ID))

		// 이미 쌍이 있는 상태에서 다시 대상이 되면 할 일이 없다
		_, _, err = idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{IsActive: &off})
		require.NoError(t, err)
		_, pairs, err = idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{IsActive: &on})
		require.NoError(t, err)
		require.Len(t, pairs.Items, 1)
		assert.Equal(t, model.SamlPairActionNone, pairs.Items[0].Action)
		assert.Len(t, f.rows(t), 1)
		assert.Equal(t, 1, f.kc.nextID, "role 을 다시 만들지 않는다")
	})
	t.Run("aws 가 아닌 SAML Config 는 실행하지 않는다", func(t *testing.T) {
		f, idp, _ := newConfigSaveFixture(t)
		gcp := seedIdpConfig(t, f.db, "gcp-saml", "gcp", model.AuthMethodSAML, true, map[string]string{"saml_provider_arn": "x"})
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(gcp.ID, &model.UpdateCspIdpConfigRequest{Config: map[string]string{configKeyUserSamlClient: "gcp-saml"}})
		require.NoError(t, err)
		assert.Nil(t, pairs)
		assert.Zero(t, f.kc.countCalls(""))
	})
	t.Run("저장 전 검증에서 거절되면 Keycloak 을 부르지 않는다", func(t *testing.T) {
		f, idp, _ := newConfigSaveFixture(t)
		bad := withUserClient(defaultManagementSamlClient)
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: bad})
		require.Error(t, err)
		assert.True(t, IsIdpConfigRequestError(err), "400: %v", err)
		assert.Nil(t, pairs)
		assert.Zero(t, f.kc.countCalls(""))
		stored, err := f.svc.configs.GetByID(f.cfg.ID)
		require.NoError(t, err)
		assert.Empty(t, stored.Config[configKeyUserSamlClient], "저장하지 않는다")
	})
	t.Run("Keycloak 이 실패해도 저장은 성공하고 warnings 로 알린다", func(t *testing.T) {
		f, idp, role := newConfigSaveFixture(t)
		f.kc.ensureErr = errors.New("Keycloak role creation failed (HTTP 500)")
		f.kc.policyErr = errors.New("Keycloak admin login failed (login failed)")
		cfg, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		assert.Equal(t, "user-saml", cfg.Config[configKeyUserSamlClient])
		require.NotNil(t, pairs)
		require.Len(t, pairs.Items, 1)
		assert.Equal(t, model.SamlPairResultFailed, pairs.Items[0].Result)
		all := strings.Join(pairs.Warnings, "\n")
		assert.Contains(t, all, "issuing SAML credentials with this role fails")
		assert.Contains(t, all, samlPairSyncAdvice)
		assert.Contains(t, all, "could not be checked")
		assert.Error(t, issueReady(t, f, role.ID))

		// 재동기화로 맞춘다
		f.kc.ensureErr = nil
		_, err = f.svc.Resync(false)
		require.NoError(t, err)
		assert.NoError(t, issueReady(t, f, role.ID))
	})
	t.Run("교환 policy 가 정상이 아니면 설정 API 를 다시 실행하라고 알린다", func(t *testing.T) {
		f, idp, _ := newConfigSaveFixture(t)
		f.kc.policyWarning = "the user token-exchange policy of the SAML client user-saml differs from the expected settings (case B: x); run POST /api/setup/keycloak-saml and follow its result"
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		assert.Contains(t, pairs.Warnings, f.kc.policyWarning)
	})
	t.Run("다른 Config 의 Role 은 건드리지 않는다", func(t *testing.T) {
		f, idp, _ := newConfigSaveFixture(t)
		other := seedIdpConfig(t, f.db, "aws-saml-2", "aws", model.AuthMethodSAML, true, withUserClient("user-saml"))
		otherRole := f.role(t, "mciam-other", nil)
		require.NoError(t, f.db.Model(otherRole).Update("csp_idp_config_id", other.ID).Error)
		f.mapRole(t, otherRole)
		_, pairs, err := idp.UpdateCspIdpConfigAndSyncPairs(f.cfg.ID, &model.UpdateCspIdpConfigRequest{Config: withUserClient("user-saml")})
		require.NoError(t, err)
		for _, it := range pairs.Items {
			assert.NotEqual(t, otherRole.ID, it.CspRoleID)
		}
		var n int64
		require.NoError(t, f.db.Model(&model.CspSamlRolePair{}).Where("owner_id = ?", otherRole.ID).Count(&n).Error)
		assert.Zero(t, n)
	})
	t.Run("새 Config 를 만들 때 값이 있으면 실행한다(속한 Role 이 아직 없음)", func(t *testing.T) {
		f, idp, _ := newConfigSaveFixture(t)
		cfg, pairs, err := idp.CreateCspIdpConfigAndSyncPairs(&model.CreateCspIdpConfigRequest{Name: "new-saml", CspAccountID: f.cfg.CspAccountID,
			AuthMethod: model.AuthMethodSAML, Config: map[string]string{"saml_provider_arn": pairProvider, configKeyUserSamlClient: "user-saml"}})
		require.NoError(t, err)
		require.NotZero(t, cfg.ID)
		require.NotNil(t, pairs)
		assert.Empty(t, pairs.Items)
		assert.Equal(t, 1, f.kc.countCalls("policy user-saml"))
		_, pairs, err = idp.CreateCspIdpConfigAndSyncPairs(&model.CreateCspIdpConfigRequest{Name: "new-legacy", CspAccountID: f.cfg.CspAccountID,
			AuthMethod: model.AuthMethodSAML, Config: map[string]string{"saml_provider_arn": pairProvider}})
		require.NoError(t, err)
		assert.Nil(t, pairs, "값이 없으면 실행하지 않는다")
	})
}
