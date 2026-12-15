package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 승인 거절과 비활성화·재활성화의 상태 전이. Keycloak 은 fake 로 바꿔 끼운다

type fakeUserKC struct {
	mockKeycloakService
	enabled               map[string]bool
	getErr, enErr, disErr error
	calls                 []string
}

func (f *fakeUserKC) GetUser(ctx context.Context, kcID string) (*gocloak.User, error) {
	f.calls = append(f.calls, "get:"+kcID)
	if f.getErr != nil {
		return nil, f.getErr
	}
	en := f.enabled[kcID]
	return &gocloak.User{ID: gocloak.StringP(kcID), Username: gocloak.StringP("user_" + kcID), Email: gocloak.StringP(""),
		FirstName: gocloak.StringP(""), LastName: gocloak.StringP(""), Enabled: gocloak.BoolP(en)}, nil
}
func (f *fakeUserKC) GetUsers(ctx context.Context, enabled *bool) ([]*gocloak.User, error) {
	var out []*gocloak.User
	for id, en := range f.enabled {
		if enabled == nil || *enabled == en {
			u, _ := f.GetUser(ctx, id)
			out = append(out, u)
		}
	}
	return out, nil
}
func (f *fakeUserKC) EnableUser(ctx context.Context, kcID string) error {
	f.calls = append(f.calls, "enable:"+kcID)
	if f.enErr != nil {
		return f.enErr
	}
	f.enabled[kcID] = true
	return nil
}
func (f *fakeUserKC) DisableUser(ctx context.Context, kcID string) error {
	f.calls = append(f.calls, "disable:"+kcID)
	if f.disErr != nil {
		return f.disErr
	}
	f.enabled[kcID] = false
	return nil
}

func newStatusTestService(t *testing.T) (*UserService, *fakeUserKC, func(kcID string, st model.UserStatus, kcEnabled bool) *model.User, func(id uint) model.UserStatus) {
	svc, db := newTestUserService(t)
	kc := &fakeUserKC{enabled: map[string]bool{}}
	svc.kc = kc
	mk := func(kcID string, st model.UserStatus, kcEnabled bool) *model.User {
		u := createTestUser(t, db, kcID, st)
		kc.enabled[kcID] = kcEnabled
		return u
	}
	status := func(id uint) model.UserStatus {
		var u model.User
		require.NoError(t, db.First(&u, id).Error)
		return u.Status
	}
	return svc, kc, mk, status
}

func isConflict(err error) bool {
	var c *UserStatusConflictError
	return errors.As(err, &c)
}

func TestRejectUser_Transitions(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)

	pending := mk("kc-pending", model.UserStatusActive, false)
	require.NoError(t, svc.RejectUser(ctx, pending.ID))
	assert.Equal(t, model.UserStatusRejected, status(pending.ID))
	assert.False(t, kc.enabled["kc-pending"], "Keycloak 은 비활성 그대로")
	assert.NotContains(t, kc.calls, "enable:kc-pending")
	assert.NotContains(t, kc.calls, "disable:kc-pending", "Keycloak 을 바꾸지 않는다")

	// 다시 거절해도 성공, 바뀌는 것 없음
	require.NoError(t, svc.RejectUser(ctx, pending.ID))
	assert.Equal(t, model.UserStatusRejected, status(pending.ID))

	approved := mk("kc-approved", model.UserStatusActive, true)
	err := svc.RejectUser(ctx, approved.ID)
	assert.True(t, isConflict(err), "승인된 사용자는 거절 불가: %v", err)
	assert.Equal(t, model.UserStatusActive, status(approved.ID))

	for _, st := range []model.UserStatus{model.UserStatusInactive, model.UserStatusWithdrawalRequested, model.UserStatusWithdrawn} {
		u := mk("kc-"+string(st), st, false)
		err := svc.RejectUser(ctx, u.ID)
		assert.True(t, isConflict(err), "%s 거절 불가: %v", st, err)
		assert.Equal(t, st, status(u.ID))
	}

	err = svc.RejectUser(ctx, 99999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "user not found")
}

func TestRejectUser_KeycloakLookupFailureKeepsDB(t *testing.T) {
	svc, kc, mk, status := newStatusTestService(t)
	u := mk("kc-pending-kcfail", model.UserStatusActive, false)
	kc.getErr = errors.New("kc down")
	err := svc.RejectUser(context.Background(), u.ID)
	require.Error(t, err)
	assert.False(t, isConflict(err), "조회 실패는 409 가 아니라 서버 오류")
	assert.Equal(t, model.UserStatusActive, status(u.ID))
}

func TestApproveUser_RejectedBecomesActive(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)
	u := mk("kc-rejected", model.UserStatusRejected, false)
	require.NoError(t, svc.ApproveUser(ctx, u.KcId))
	assert.Equal(t, model.UserStatusActive, status(u.ID))
	assert.True(t, kc.enabled[u.KcId])

	// 일반 승인 대기 사용자는 Keycloak 만 활성화, DB 는 ACTIVE 그대로
	p := mk("kc-pending-approve", model.UserStatusActive, false)
	require.NoError(t, svc.ApproveUser(ctx, p.KcId))
	assert.Equal(t, model.UserStatusActive, status(p.ID))
	assert.True(t, kc.enabled[p.KcId])

	// Keycloak 실패 → 오류, DB 그대로
	r := mk("kc-rejected-kcfail", model.UserStatusRejected, false)
	kc.enErr = errors.New("kc down")
	require.Error(t, svc.ApproveUser(ctx, r.KcId))
	assert.Equal(t, model.UserStatusRejected, status(r.ID))
}

func TestDeactivateUser_OnlyApprovedActive(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)

	ok := mk("kc-active-ok", model.UserStatusActive, true)
	require.NoError(t, svc.DeactivateUser(ctx, ok.ID, "kc-admin"))
	assert.Equal(t, model.UserStatusInactive, status(ok.ID))
	assert.False(t, kc.enabled[ok.KcId])

	pending := mk("kc-pending-de", model.UserStatusActive, false)
	err := svc.DeactivateUser(ctx, pending.ID, "kc-admin")
	assert.True(t, isConflict(err), "승인 대기: %v", err)
	assert.Equal(t, model.UserStatusActive, status(pending.ID))

	for _, st := range []model.UserStatus{model.UserStatusWithdrawn, model.UserStatusWithdrawalRequested, model.UserStatusRejected} {
		u := mk("kc-de-"+string(st), st, st == model.UserStatusWithdrawalRequested)
		err := svc.DeactivateUser(ctx, u.ID, "kc-admin")
		assert.True(t, isConflict(err), "%s: %v", st, err)
		assert.Equal(t, st, status(u.ID))
		assert.NotContains(t, kc.calls, "disable:"+u.KcId)
	}

	// 기존 규칙은 그대로(400 계열 메시지)
	in := mk("kc-already-inactive", model.UserStatusInactive, false)
	err = svc.DeactivateUser(ctx, in.ID, "kc-admin")
	require.Error(t, err)
	assert.False(t, isConflict(err))
	assert.Equal(t, "user is already inactive", err.Error())
}

func TestDeactivateUser_KeycloakFailureKeepsDB(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)
	u := mk("kc-de-fail", model.UserStatusActive, true)
	kc.disErr = errors.New("kc down")
	require.Error(t, svc.DeactivateUser(ctx, u.ID, "kc-admin"))
	assert.Equal(t, model.UserStatusActive, status(u.ID))

	kc.disErr = nil
	kc.getErr = errors.New("kc down")
	err := svc.DeactivateUser(ctx, u.ID, "kc-admin")
	require.Error(t, err)
	assert.False(t, isConflict(err))
	assert.Equal(t, model.UserStatusActive, status(u.ID))
	n := 0
	for _, c := range kc.calls {
		if c == "disable:"+u.KcId {
			n++
		}
	}
	assert.Equal(t, 1, n, "Keycloak 조회가 실패하면 비활성화를 호출하지 않는다")
}

// 재현했던 우회: 탈퇴·탈퇴 신청·승인 대기 사용자가 비활성화 → 재활성화로 ACTIVE 가 되던 경로가 막힌다
func TestReactivationBypassBlocked(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)
	cases := []struct {
		kc      string
		st      model.UserStatus
		enabled bool
	}{
		{"kc-by-withdrawn", model.UserStatusWithdrawn, false},
		{"kc-by-wr", model.UserStatusWithdrawalRequested, true},
		{"kc-by-pending", model.UserStatusActive, false},
		{"kc-by-rejected", model.UserStatusRejected, false},
	}
	for _, c := range cases {
		u := mk(c.kc, c.st, c.enabled)
		assert.Error(t, svc.DeactivateUser(ctx, u.ID, "kc-admin"), c.kc)
		assert.Error(t, svc.ActivateUser(ctx, u.ID), c.kc)
		assert.Equal(t, c.st, status(u.ID), c.kc)
		assert.Equal(t, c.enabled, kc.enabled[c.kc], c.kc)
	}
}

func TestActivateUser_KeycloakFailureKeepsDB(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)
	u := mk("kc-ac", model.UserStatusInactive, false)
	kc.enErr = errors.New("kc down")
	require.Error(t, svc.ActivateUser(ctx, u.ID))
	assert.Equal(t, model.UserStatusInactive, status(u.ID))
	kc.enErr = nil
	require.NoError(t, svc.ActivateUser(ctx, u.ID))
	assert.Equal(t, model.UserStatusActive, status(u.ID))
	assert.True(t, kc.enabled[u.KcId])
}

// 대기 목록(enabled=false)에서 거절·비활성·탈퇴 사용자를 구분할 수 있도록 DB 상태를 응답에 넣는다
func TestListUsers_IncludesDBStatus(t *testing.T) {
	ctx := context.Background()
	svc, _, mk, _ := newStatusTestService(t)
	mk("kc-l-pending", model.UserStatusActive, false)
	mk("kc-l-rejected", model.UserStatusRejected, false)
	mk("kc-l-inactive", model.UserStatusInactive, false)
	mk("kc-l-active", model.UserStatusActive, true)
	disabled := false
	users, err := svc.ListUsers(ctx, &disabled)
	require.NoError(t, err)
	got := map[string]model.UserStatus{}
	for _, u := range users {
		got[u.KcId] = u.Status
	}
	assert.Equal(t, map[string]model.UserStatus{
		"kc-l-pending":  model.UserStatusActive,
		"kc-l-rejected": model.UserStatusRejected,
		"kc-l-inactive": model.UserStatusInactive,
	}, got)
}

// 승인은 승인 대기·거절 사용자만. 비활성·탈퇴·탈퇴 신청 사용자는 Keycloak 을 바꾸지 않고 거부한다
func TestApproveUser_OnlyPendingOrRejected(t *testing.T) {
	ctx := context.Background()
	svc, kc, mk, status := newStatusTestService(t)

	for _, c := range []struct {
		kc      string
		st      model.UserStatus
		enabled bool
	}{
		{"kc-ap-inactive", model.UserStatusInactive, false},
		{"kc-ap-withdrawn", model.UserStatusWithdrawn, false},
		{"kc-ap-wr", model.UserStatusWithdrawalRequested, true},
	} {
		u := mk(c.kc, c.st, c.enabled)
		err := svc.ApproveUser(ctx, c.kc)
		assert.True(t, isConflict(err), "%s: %v", c.st, err)
		assert.Equal(t, c.st, status(u.ID))
		assert.Equal(t, c.enabled, kc.enabled[c.kc])
		assert.NotContains(t, kc.calls, "enable:"+c.kc)
	}

	// 이미 승인된 사용자: 성공, Keycloak 호출 없음
	a := mk("kc-ap-approved", model.UserStatusActive, true)
	require.NoError(t, svc.ApproveUser(ctx, a.KcId))
	assert.Equal(t, model.UserStatusActive, status(a.ID))
	assert.NotContains(t, kc.calls, "enable:"+a.KcId)

	// 승인 대기인데 Keycloak 조회 실패: 오류(409 아님), 바뀌지 않음
	p := mk("kc-ap-kcfail", model.UserStatusActive, false)
	kc.getErr = errors.New("kc down")
	err := svc.ApproveUser(ctx, p.KcId)
	require.Error(t, err)
	assert.False(t, isConflict(err))
	assert.False(t, kc.enabled[p.KcId])
	assert.NotContains(t, kc.calls, "enable:"+p.KcId)
}
