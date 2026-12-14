package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// IAM-TECH-058 3단계: 대상 Role 쌍 반영·정리·재동기화 (Keycloak 은 가짜, DB 는 SQLite)

const pairProvider = "arn:aws:iam::111111111111:saml-provider/kc"

// fakePairKC Keycloak 의 role·할당 상태를 흉내 낸다 (assignPair·Remove 와 같은 규칙)
type fakePairKC struct {
	mu         sync.Mutex
	clients    map[string]bool   // 있는 SAML 클라이언트
	roles      map[string]string // client|pair → role id
	assigned   map[string]bool   // client|pair → 사용자용 서비스 계정에 할당됨
	nextID     int
	ensureErr  error
	removeErr  error
	problemErr error
	calls      []string
	// policyWarning·policyErr 교환 policy 확인 결과
	policyWarning string
	policyErr     error
}

func newFakePairKC(clients ...string) *fakePairKC {
	f := &fakePairKC{clients: map[string]bool{}, roles: map[string]string{}, assigned: map[string]bool{}}
	for _, c := range clients {
		f.clients[c] = true
	}
	return f
}

func pairKey(client, pair string) string { return client + "|" + pair }

func (f *fakePairKC) Ensure(_ context.Context, row *model.CspSamlRolePair, save func(*model.CspSamlRolePair) error) (error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "ensure "+row.Pair)
	if f.ensureErr != nil {
		return nil, f.ensureErr
	}
	if !f.clients[row.SamlClientID] {
		return fmt.Errorf("the SAML client %q does not exist in Keycloak", row.SamlClientID), nil
	}
	key := pairKey(row.SamlClientID, row.Pair)
	created := false
	if f.roles[key] == "" {
		f.nextID++
		f.roles[key], created = fmt.Sprintf("kc-role-%d", f.nextID), true
	}
	same := row.KeycloakRoleID == f.roles[key]
	assigned := f.assigned[key]
	row.RoleCreatedByIam = created || (same && row.RoleCreatedByIam)
	row.AssignedByIam = same && assigned && row.AssignedByIam
	row.KeycloakRoleID = f.roles[key]
	if err := save(row); err != nil {
		return nil, err
	}
	if !assigned {
		f.assigned[key], row.AssignedByIam = true, true
	}
	return nil, nil
}

func (f *fakePairKC) Problem(_ context.Context, row *model.CspSamlRolePair) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "check "+row.Pair)
	key := pairKey(row.SamlClientID, row.Pair)
	switch {
	case f.problemErr != nil:
		return "", f.problemErr
	case !f.clients[row.SamlClientID]:
		return "the SAML client does not exist", nil
	case f.roles[key] == "":
		return "the role pair does not exist in Keycloak", nil
	case !f.assigned[key]:
		return "the role pair is not assigned", nil
	}
	return "", nil
}

func (f *fakePairKC) Remove(_ context.Context, row *model.CspSamlRolePair) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "remove "+row.Pair)
	if !row.AssignedByIam && !row.RoleCreatedByIam {
		return nil
	}
	if f.removeErr != nil {
		return f.removeErr
	}
	key := pairKey(row.SamlClientID, row.Pair)
	id := f.roles[key]
	if id == "" {
		return nil
	}
	if row.AssignedByIam {
		f.assigned[key] = false
	}
	if row.RoleCreatedByIam && id == row.KeycloakRoleID {
		delete(f.roles, key)
		delete(f.assigned, key)
	}
	return nil
}

func (f *fakePairKC) PolicyWarning(_ context.Context, client string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "policy "+client)
	return f.policyWarning, f.policyErr
}

func (f *fakePairKC) has(client, pair string) (role, assigned bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := pairKey(client, pair)
	return f.roles[key] != "", f.assigned[key]
}

func (f *fakePairKC) countCalls(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type pairFixture struct {
	db     *gorm.DB
	svc    *SamlPairService
	kc     *fakePairKC
	cfg    *model.CspIdpConfig
	master *model.RoleMaster
}

// newPairFixture 서비스 계정 방식 SAML Config(saml_client_id=user-saml) 하나
func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.RoleMaster{}, &model.RoleMasterCspRoleMapping{}))
	cfg := seedIdpConfig(t, db, "aws-saml", "aws", model.AuthMethodSAML, true, map[string]string{
		"role_arn": testManagementRoleArn, "saml_provider_arn": pairProvider,
		configKeyManagementSamlClient: defaultManagementSamlClient, configKeyUserSamlClient: "user-saml"})
	master := &model.RoleMaster{Name: "pair-master"}
	require.NoError(t, db.Create(master).Error)
	kc := newFakePairKC("user-saml", "role-saml")
	svc := NewSamlPairService(db)
	svc.kc = kc
	return &pairFixture{db: db, svc: svc, kc: kc, cfg: cfg, master: master}
}

func (f *pairFixture) role(t *testing.T, name string, ext map[string]interface{}) *model.CspRole {
	t.Helper()
	// fixture 의 값을 가리키지 않게 복사한다 (gorm Update 가 포인터 필드를 통해 fixture 값을 바꾸지 않도록)
	cfgID, accountID := f.cfg.ID, f.cfg.CspAccountID
	role := &model.CspRole{Name: name, CspType: "aws", Status: "created", IamIdentifier: "arn:aws:iam::111111111111:role/" + name,
		IdpIdentifier: pairProvider, CspIdpConfigID: &cfgID, CspAccountID: &accountID, ExtendedConfig: ext}
	require.NoError(t, f.db.Create(role).Error)
	return role
}

func (f *pairFixture) mapRole(t *testing.T, role *model.CspRole) {
	t.Helper()
	require.NoError(t, f.db.Create(&model.RoleMasterCspRoleMapping{RoleID: f.master.ID, CspRoleID: role.ID, AuthMethod: constants.AuthMethodSAML}).Error)
}

func (f *pairFixture) rows(t *testing.T) []*model.CspSamlRolePair {
	t.Helper()
	var rows []*model.CspSamlRolePair
	require.NoError(t, f.db.Order("id").Find(&rows).Error)
	return rows
}

func TestSamlPair_SyncOnMapping(t *testing.T) {
	f := newPairFixture(t)
	role := f.role(t, "mciam-u1", nil)
	pair := issueSamlPair(role)

	out, warnings, err := f.svc.SyncRolePair(role.ID)
	require.NoError(t, err)
	assert.Nil(t, out, "매핑도 기록도 없으면 아무것도 하지 않는다")
	assert.Empty(t, warnings)
	assert.Zero(t, f.kc.countCalls(""))

	f.mapRole(t, role)
	for i := 0; i < 2; i++ { // 다시 저장해도 결과가 같다
		out, warnings, err = f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		require.NotNil(t, out)
		assert.Equal(t, model.SamlPairApplied, out.Status)
		assert.Equal(t, "user-saml", out.SamlClientID)
		assert.Equal(t, pair, out.Pair)
		assert.Empty(t, warnings)
	}
	exists, assigned := f.kc.has("user-saml", pair)
	assert.True(t, exists && assigned)
	rows := f.rows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, model.SamlPairOwnerCspRole, rows[0].OwnerType)
	assert.Equal(t, model.SamlPairPurposeIssue, rows[0].Purpose)
	assert.Equal(t, SamlExchangeClientIssue, rows[0].ExchangeClientID)
	assert.True(t, rows[0].RoleCreatedByIam && rows[0].AssignedByIam)
}

// 판단 기준(소속 Config 의 saml_client_id)과 실제 클라이언트(공통 함수 결과)가 다른 경우
func TestSamlPair_UsesCommonClient(t *testing.T) {
	t.Run("CspRole 값이 Config 값과 다르면 CspRole 값의 클라이언트에 쌍을 만들고 알린다", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-u1", map[string]interface{}{configKeyUserSamlClient: "role-saml"})
		f.mapRole(t, role)
		out, warnings, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Equal(t, "role-saml", out.SamlClientID)
		assert.Equal(t, model.SamlPairApplied, out.Status)
		exists, _ := f.kc.has("role-saml", issueSamlPair(role))
		assert.True(t, exists)
		exists, _ = f.kc.has("user-saml", issueSamlPair(role))
		assert.False(t, exists, "Config 값의 클라이언트에는 만들지 않는다")
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "check the token-exchange permission, policy and role list mapper of \"role-saml\"")
		got, err := userSamlClientID(mustLoad(t, f, role.ID))
		require.NoError(t, err)
		assert.Equal(t, out.SamlClientID, got, "발급과 같은 클라이언트")
	})
	t.Run("그 클라이언트가 Keycloak 에 없으면 failed 와 안내", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-u1", map[string]interface{}{configKeyUserSamlClient: "missing-saml"})
		f.mapRole(t, role)
		out, warnings, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Equal(t, model.SamlPairFailed, out.Status)
		assert.Contains(t, out.Error, "does not exist")
		assert.Contains(t, strings.Join(warnings, "\n"), samlPairSyncAdvice)
	})
	t.Run("CspRole 값만 있고 Config 값이 없으면 password grant 이고 쌍을 만들지 않는다", func(t *testing.T) {
		f := newPairFixture(t)
		f.cfg.Config = map[string]string{"role_arn": testManagementRoleArn, "saml_provider_arn": pairProvider}
		require.NoError(t, f.db.Save(f.cfg).Error)
		role := f.role(t, "mciam-u1", map[string]interface{}{configKeyUserSamlClient: "urn:amazon:webservices"})
		f.mapRole(t, role)
		out, warnings, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Nil(t, out)
		assert.Empty(t, warnings)
		assert.Empty(t, f.rows(t))
		assert.Zero(t, f.kc.countCalls(""))
	})
}

func mustLoad(t *testing.T, f *pairFixture, id uint) *model.CspRole {
	t.Helper()
	role, err := f.svc.loadRole(id)
	require.NoError(t, err)
	return role
}

func TestSamlPair_FailuresDoNotFailTheSave(t *testing.T) {
	t.Run("Keycloak 호출 실패", func(t *testing.T) {
		f := newPairFixture(t)
		f.kc.ensureErr = errors.New("Keycloak role creation failed (HTTP 500)")
		role := f.role(t, "mciam-u1", nil)
		f.mapRole(t, role)
		out, warnings, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err, "매핑 저장은 실패로 바꾸지 않는다")
		assert.Equal(t, model.SamlPairFailed, out.Status)
		assert.Contains(t, out.Error, "HTTP 500")
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "issuing SAML credentials with this role fails")
		assert.Equal(t, model.SamlPairFailed, f.rows(t)[0].Status)

		f.kc.ensureErr = nil
		out, _, err = f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Equal(t, model.SamlPairApplied, out.Status, "다시 저장하면 맞춘다")
	})
	t.Run("255자를 넘는 쌍은 Keycloak 을 부르지 않는다", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-"+strings.Repeat("a", 58), nil)
		require.NoError(t, f.db.Model(role).Update("iam_identifier", "arn:aws:iam::111111111111:role/"+strings.Repeat("p/", 100)+"x").Error)
		f.mapRole(t, role)
		out, _, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Equal(t, model.SamlPairFailed, out.Status)
		assert.Contains(t, out.Error, "over the Keycloak limit")
		assert.Zero(t, f.kc.countCalls("ensure"))
	})
}

func TestSamlPair_ChangeAndShared(t *testing.T) {
	t.Run("ARN 이 바뀌면 새 쌍을 만든 뒤 이전 쌍을 지운다", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-u1", nil)
		f.mapRole(t, role)
		_, _, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		oldPair := issueSamlPair(role)
		require.NoError(t, f.db.Model(role).Update("iam_identifier", "arn:aws:iam::111111111111:role/mciam-u1-new").Error)
		out, warnings, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		assert.Empty(t, warnings)
		assert.Equal(t, "arn:aws:iam::111111111111:role/mciam-u1-new,"+pairProvider, out.Pair)
		exists, _ := f.kc.has("user-saml", oldPair)
		assert.False(t, exists, "IAM 이 만든 이전 쌍은 지운다")
		exists, assigned := f.kc.has("user-saml", out.Pair)
		assert.True(t, exists && assigned)
		require.Len(t, f.rows(t), 1)
		calls := strings.Join(f.kc.calls, ",")
		assert.Less(t, strings.LastIndex(calls, "ensure "+out.Pair), strings.Index(calls, "remove "+oldPair), "새 쌍을 먼저 반영한다")
	})
	t.Run("같은 쌍을 다른 Role 이 쓰면 마지막 사용처가 없어질 때만 지운다", func(t *testing.T) {
		f := newPairFixture(t)
		a := f.role(t, "mciam-a", nil)
		b := f.role(t, "mciam-b", nil)
		require.NoError(t, f.db.Model(b).Update("iam_identifier", a.IamIdentifier).Error)
		f.mapRole(t, a)
		f.mapRole(t, b)
		for _, r := range []*model.CspRole{a, b} {
			_, _, err := f.svc.SyncRolePair(r.ID)
			require.NoError(t, err)
		}
		pair := issueSamlPair(a)
		removed, warnings := f.svc.RemoveRolePairs(a.ID)
		assert.Equal(t, 1, removed)
		assert.Empty(t, warnings)
		exists, assigned := f.kc.has("user-saml", pair)
		assert.True(t, exists && assigned, "b 가 아직 쓴다")
		rows := f.rows(t)
		require.Len(t, rows, 1)
		assert.True(t, rows[0].RoleCreatedByIam && rows[0].AssignedByIam, "IAM 이 만든 표시를 넘겨받는다")
		removed, _ = f.svc.RemoveRolePairs(b.ID)
		assert.Equal(t, 1, removed)
		exists, _ = f.kc.has("user-saml", pair)
		assert.False(t, exists)
	})
	t.Run("관리자가 만든 role 은 지우지 않고 IAM 이 한 할당만 푼다", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-u1", nil)
		f.kc.roles[pairKey("user-saml", issueSamlPair(role))] = "admin-role"
		f.mapRole(t, role)
		_, _, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		row := f.rows(t)[0]
		assert.False(t, row.RoleCreatedByIam)
		assert.True(t, row.AssignedByIam)
		f.svc.RemoveRolePairs(role.ID)
		exists, assigned := f.kc.has("user-saml", issueSamlPair(role))
		assert.True(t, exists, "관리자가 만든 role 은 남는다")
		assert.False(t, assigned)
	})
	t.Run("Keycloak 에서 지우지 못하면 기록을 failed 로 남긴다", func(t *testing.T) {
		f := newPairFixture(t)
		role := f.role(t, "mciam-u1", nil)
		f.mapRole(t, role)
		_, _, err := f.svc.SyncRolePair(role.ID)
		require.NoError(t, err)
		f.kc.removeErr = errors.New("Keycloak role deletion failed (HTTP 500)")
		removed, warnings := f.svc.RemoveRolePairs(role.ID)
		assert.Zero(t, removed)
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], samlPairSyncAdvice)
		rows := f.rows(t)
		require.Len(t, rows, 1)
		assert.Equal(t, model.SamlPairFailed, rows[0].Status)
		assert.Contains(t, rows[0].LastError, "removal failed")
	})
}

// 재동기화: DB 의 매핑·CspRole 로 있어야 할 쌍을 계산한다. dryRun 의 계획과 실제 실행의 할 일이 같다
func TestSamlPair_Resync(t *testing.T) {
	f := newPairFixture(t)
	// (a) Config 에 saml_client_id 를 넣기 전에 매핑한 Role: 기록이 없다
	before := f.role(t, "mciam-before", nil)
	f.mapRole(t, before)
	// (b) Keycloak 에서 지워진 쌍
	gone := f.role(t, "mciam-gone", nil)
	f.mapRole(t, gone)
	_, _, err := f.svc.SyncRolePair(gone.ID)
	require.NoError(t, err)
	delete(f.kc.roles, pairKey("user-saml", issueSamlPair(gone)))
	delete(f.kc.assigned, pairKey("user-saml", issueSamlPair(gone)))
	// (c) 실패한 기록
	failed := f.role(t, "mciam-failed", nil)
	f.mapRole(t, failed)
	f.kc.ensureErr = errors.New("boom")
	_, _, err = f.svc.SyncRolePair(failed.ID)
	require.NoError(t, err)
	f.kc.ensureErr = nil
	// (c2) Keycloak 에는 맞게 있지만 기록만 failed (발급 전 확인은 applied 여야 통과한다)
	stale := f.role(t, "mciam-stale", nil)
	f.mapRole(t, stale)
	_, _, err = f.svc.SyncRolePair(stale.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.CspSamlRolePair{}).Where("owner_id = ?", stale.ID).Updates(map[string]interface{}{"status": model.SamlPairFailed, "last_error": "save failed"}).Error)
	// (d) 이미 맞는 쌍
	ok := f.role(t, "mciam-ok", nil)
	f.mapRole(t, ok)
	_, _, err = f.svc.SyncRolePair(ok.ID)
	require.NoError(t, err)
	// (e) 지워진 CspRole 의 기록
	deleted := f.role(t, "mciam-deleted", nil)
	f.mapRole(t, deleted)
	_, _, err = f.svc.SyncRolePair(deleted.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.Where("csp_role_id = ?", deleted.ID).Delete(&model.RoleMasterCspRoleMapping{}).Error)
	require.NoError(t, f.db.Delete(&model.CspRole{}, deleted.ID).Error)
	// (f) ARN 이 바뀌어 필요 없어진 쌍
	moved := f.role(t, "mciam-moved", nil)
	f.mapRole(t, moved)
	_, _, err = f.svc.SyncRolePair(moved.ID)
	require.NoError(t, err)
	movedOld := issueSamlPair(moved)
	require.NoError(t, f.db.Model(moved).Update("iam_identifier", "arn:aws:iam::111111111111:role/mciam-moved2").Error)
	// (g) 기존 방식으로 돌아간 Config 의 쌍은 두고, 관리용 쌍은 보지 않는다
	other := seedIdpConfig(t, f.db, "aws-saml-old", "aws", model.AuthMethodSAML, true, map[string]string{"saml_provider_arn": pairProvider})
	legacy := f.role(t, "mciam-legacy", nil)
	f.mapRole(t, legacy)
	_, _, err = f.svc.SyncRolePair(legacy.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(legacy).Update("csp_idp_config_id", other.ID).Error)
	mgmtRow := &model.CspSamlRolePair{OwnerType: model.SamlPairOwnerIdpConfig, OwnerID: f.cfg.ID, Purpose: model.SamlPairPurposeManagement,
		SamlClientID: defaultManagementSamlClient, ExchangeClientID: SamlExchangeClientManagement, Pair: testManagementRoleArn + "," + pairProvider,
		Status: model.SamlPairApplied, RoleCreatedByIam: true, AssignedByIam: true}
	require.NoError(t, f.svc.pairs.Save(mgmtRow))
	// (a) 를 위해 Config 값을 넣은 것과 같은 상태: 기록 없이 매핑만 있다 (위에서 SyncRolePair 를 부르지 않았다)

	plan, err := f.svc.Resync(true)
	require.NoError(t, err)
	assert.True(t, plan.DryRun)
	actions := map[string]string{}
	for _, it := range plan.Items {
		key := it.CspRoleName
		if it.Action == model.SamlPairActionRemove && it.CspRoleName == "mciam-moved" {
			key = "mciam-moved(old)"
		}
		actions[key] = it.Action
		if it.Action == model.SamlPairActionCreate || it.Action == model.SamlPairActionRepair || it.Action == model.SamlPairActionRemove {
			assert.Equal(t, model.SamlPairResultPlanned, it.Result)
			assert.NotEmpty(t, it.Reason, "이유를 보여 준다: %+v", it)
		}
	}
	want := map[string]string{
		"mciam-before": model.SamlPairActionCreate, "mciam-gone": model.SamlPairActionRepair, "mciam-failed": model.SamlPairActionRepair, "mciam-stale": model.SamlPairActionRepair,
		"mciam-ok": model.SamlPairActionNone, "": model.SamlPairActionRemove, "mciam-moved(old)": model.SamlPairActionRemove,
		"mciam-moved": model.SamlPairActionCreate, "mciam-legacy": model.SamlPairActionKeep,
	}
	assert.Equal(t, want, actions)
	rowsBefore := f.rows(t)
	ensureBefore, removeBefore := f.kc.countCalls("ensure"), f.kc.countCalls("remove")

	// dryRun 은 아무것도 바꾸지 않는다
	assert.Equal(t, rowsBefore, f.rows(t))
	assert.Equal(t, ensureBefore, f.kc.countCalls("ensure"))
	assert.Equal(t, removeBefore, f.kc.countCalls("remove"))
	exists, _ := f.kc.has("user-saml", issueSamlPair(gone))
	assert.False(t, exists)

	res, err := f.svc.Resync(false)
	require.NoError(t, err)
	require.Len(t, res.Items, len(plan.Items))
	for i, it := range res.Items {
		assert.Equal(t, plan.Items[i].Action, it.Action, "dryRun 과 같은 할 일: %+v", it)
		switch it.Action {
		case model.SamlPairActionCreate, model.SamlPairActionRepair:
			assert.Equal(t, model.SamlPairResultApplied, it.Result, "%+v", it)
		case model.SamlPairActionRemove:
			assert.Equal(t, model.SamlPairResultRemoved, it.Result, "%+v", it)
		default:
			assert.Equal(t, model.SamlPairResultUnchanged, it.Result, "%+v", it)
		}
	}
	for _, r := range []*model.CspRole{before, gone, failed, stale, ok} {
		exists, assigned := f.kc.has("user-saml", issueSamlPair(r))
		assert.True(t, exists && assigned, r.Name)
	}
	var staleRow model.CspSamlRolePair
	require.NoError(t, f.db.Where("owner_id = ?", stale.ID).First(&staleRow).Error)
	assert.Equal(t, model.SamlPairApplied, staleRow.Status, "기록도 applied 로 맞춘다")
	exists, _ = f.kc.has("user-saml", movedOld)
	assert.False(t, exists)
	exists, _ = f.kc.has("user-saml", issueSamlPair(deleted))
	assert.False(t, exists)
	exists, _ = f.kc.has("user-saml", issueSamlPair(legacy))
	assert.True(t, exists, "기존 방식 Config 의 쌍은 남긴다")
	var mgmt model.CspSamlRolePair
	require.NoError(t, f.db.First(&mgmt, mgmtRow.ID).Error)
	assert.Equal(t, model.SamlPairApplied, mgmt.Status, "관리용 쌍은 그대로")

	// 다시 실행하면 할 일이 없다
	again, err := f.svc.Resync(false)
	require.NoError(t, err)
	for _, it := range again.Items {
		assert.Contains(t, []string{model.SamlPairActionNone, model.SamlPairActionKeep}, it.Action, "%+v", it)
	}
}

func TestSamlPair_ResyncKeycloakCheckError(t *testing.T) {
	f := newPairFixture(t)
	role := f.role(t, "mciam-u1", nil)
	f.mapRole(t, role)
	_, _, err := f.svc.SyncRolePair(role.ID)
	require.NoError(t, err)
	f.kc.problemErr = &kcCallError{Op: "role lookup", Status: http.StatusInternalServerError}
	res, err := f.svc.Resync(false)
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, model.SamlPairActionSkip, res.Items[0].Action, "확인하지 못하면 바꾸지 않는다")
	assert.Contains(t, res.Items[0].Reason, "could not be checked")
}

// 동시에 매핑을 저장해도 쌍은 하나이고 Keycloak role 도 하나다 (같은 프로세스)
func TestSamlPair_ConcurrentSync(t *testing.T) {
	f := newPairFixture(t)
	role := f.role(t, "mciam-u1", nil)
	f.mapRole(t, role)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, _, err := f.svc.SyncRolePair(role.ID)
			assert.NoError(t, err)
			if assert.NotNil(t, out) {
				assert.Equal(t, model.SamlPairApplied, out.Status)
			}
		}()
	}
	wg.Wait()
	assert.Len(t, f.rows(t), 1)
	assert.Equal(t, 1, f.kc.nextID, "role 은 한 번만 만든다")
}

// CspRole 삭제: 쌍을 먼저 지운 뒤 AWS 삭제가 실패하면 응답·warnings 로 알리고, 재동기화로 다시 맞춘다
func TestDeleteCspRole_RemovesSamlPairAndReportsFailure(t *testing.T) {
	d := newDeleteFixture(t, model.CspRoleOriginCreated)
	samlCfg := seedIdpConfig(t, d.db, "aws-saml", "aws", model.AuthMethodSAML, true, map[string]string{
		"role_arn": testManagementRoleArn, "saml_provider_arn": pairProvider,
		configKeyManagementSamlClient: defaultManagementSamlClient, configKeyUserSamlClient: "user-saml"})
	require.NoError(t, d.db.Model(d.role).Updates(map[string]interface{}{"csp_idp_config_id": samlCfg.ID, "csp_account_id": samlCfg.CspAccountID, "idp_identifier": pairProvider}).Error)
	require.NoError(t, d.db.Model(&model.RoleMasterCspRoleMapping{}).Where("csp_role_id = ?", d.role.ID).Update("auth_method", constants.AuthMethodSAML).Error)
	kc := newFakePairKC("user-saml")
	pairs := NewSamlPairService(d.db)
	pairs.kc = kc
	d.svc.samlPairs = pairs
	_, _, err := pairs.SyncRolePair(d.role.ID)
	require.NoError(t, err)
	role := mustLoadRole(t, pairs, d.role.ID)
	pair := issueSamlPair(role)
	exists, _ := kc.has("user-saml", pair)
	require.True(t, exists)

	d.awsRole(nil, nil, nil)
	d.api.deleteRoleErr = errors.New("AWS 500")
	result, err := d.svc.DeleteCspRole(d.role.ID)
	require.Error(t, err)
	assert.Nil(t, result)
	be, ok := AsPolicyBindingError(err)
	require.True(t, ok)
	assert.Contains(t, be.Msg, "SAML role pair of this CSP role was already removed")
	warnings, _ := be.Details["warnings"].([]string)
	require.NotEmpty(t, warnings)
	assert.Contains(t, strings.Join(warnings, "\n"), "issuing SAML credentials with this role fails")
	exists, _ = kc.has("user-saml", pair)
	assert.False(t, exists, "AWS Role 을 지우기 전에 발급 권한을 먼저 없앴다")
	var n int64
	require.NoError(t, d.db.Model(&model.CspRole{}).Where("id = ?", d.role.ID).Count(&n).Error)
	assert.Equal(t, int64(1), n, "CspRole·매핑은 남는다")

	res, err := pairs.Resync(false)
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, model.SamlPairActionCreate, res.Items[0].Action)
	exists, assigned := kc.has("user-saml", pair)
	assert.True(t, exists && assigned, "재동기화로 다시 맞춘다")

	// 삭제가 성공하면 쌍과 기록이 모두 없다
	d.api.deleteRoleErr = nil
	result, err = d.svc.DeleteCspRole(d.role.ID)
	require.NoError(t, err)
	assert.Nil(t, result, "경고가 없으면 지금처럼 204")
	exists, _ = kc.has("user-saml", pair)
	assert.False(t, exists)
	var rows int64
	require.NoError(t, d.db.Model(&model.CspSamlRolePair{}).Count(&rows).Error)
	assert.Zero(t, rows)
}

func mustLoadRole(t *testing.T, s *SamlPairService, id uint) *model.CspRole {
	t.Helper()
	role, err := s.loadRole(id)
	require.NoError(t, err)
	require.NotNil(t, role)
	return role
}

// 쌍 정리가 실패해도 삭제는 성공하고 warnings 로 알린다
func TestDeleteCspRole_SamlPairRemovalFailureIsWarning(t *testing.T) {
	d := newDeleteFixture(t, model.CspRoleOriginCreated)
	pairs := NewSamlPairService(d.db)
	kc := newFakePairKC("user-saml")
	kc.removeErr = errors.New("Keycloak role deletion failed (HTTP 500)")
	pairs.kc = kc
	d.svc.samlPairs = pairs
	require.NoError(t, pairs.pairs.Save(&model.CspSamlRolePair{OwnerType: model.SamlPairOwnerCspRole, OwnerID: d.role.ID, Purpose: model.SamlPairPurposeIssue,
		SamlClientID: "user-saml", ExchangeClientID: SamlExchangeClientIssue, Pair: "p", Status: model.SamlPairApplied, RoleCreatedByIam: true}))
	d.awsRole(nil, nil, nil)
	result, err := d.svc.DeleteCspRole(d.role.ID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "deleted", result.Result)
	assert.Contains(t, strings.Join(result.Warnings, "\n"), samlPairSyncAdvice)
	var rows []*model.CspSamlRolePair
	require.NoError(t, d.db.Find(&rows).Error)
	require.Len(t, rows, 1, "기록은 남아 재동기화로 다시 시도한다")
	res, err := pairs.Resync(true)
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, model.SamlPairActionRemove, res.Items[0].Action)
	assert.Equal(t, "the CSP role was deleted", res.Items[0].Reason)
}
