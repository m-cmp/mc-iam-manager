package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 사용자 승인·거절(/status)과 비활성화·재활성화 API 의 응답 코드

type statusFakeKC struct {
	service.KeycloakService // 쓰지 않는 메서드는 호출되면 panic
	enabled                 map[string]bool
}

func (f *statusFakeKC) GetUser(ctx context.Context, kcID string) (*gocloak.User, error) {
	return &gocloak.User{ID: gocloak.StringP(kcID), Username: gocloak.StringP("u-" + kcID), Email: gocloak.StringP(""),
		FirstName: gocloak.StringP(""), LastName: gocloak.StringP(""), Enabled: gocloak.BoolP(f.enabled[kcID])}, nil
}
func (f *statusFakeKC) EnableUser(ctx context.Context, kcID string) error {
	f.enabled[kcID] = true
	return nil
}
func (f *statusFakeKC) DisableUser(ctx context.Context, kcID string) error {
	f.enabled[kcID] = false
	return nil
}

type statusEnv struct {
	t  *testing.T
	db *gorm.DB
	kc *statusFakeKC
	h  *UserHandler
}

func newStatusEnv(t *testing.T) *statusEnv {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}))
	kc := &statusFakeKC{enabled: map[string]bool{}}
	return &statusEnv{t: t, db: db, kc: kc, h: &UserHandler{userService: service.NewUserServiceWithKeycloak(db, kc)}}
}

func (e *statusEnv) user(kcID string, st model.UserStatus, enabled bool) uint {
	require.NoError(e.t, e.db.Model(&model.User{}).Create(map[string]interface{}{"username": "u-" + kcID, "kc_id": kcID, "status": string(st)}).Error)
	var u model.User
	require.NoError(e.t, e.db.Where("kc_id = ?", kcID).First(&u).Error)
	e.kc.enabled[kcID] = enabled
	return u.ID
}

func (e *statusEnv) status(id uint) model.UserStatus {
	var u model.User
	require.NoError(e.t, e.db.First(&u, id).Error)
	return u.Status
}

func (e *statusEnv) call(fn func(echo.Context) error, id uint, body string, roles ...string) *httptest.ResponseRecorder {
	ec := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := ec.NewContext(req, rec)
	c.SetParamNames("userId")
	c.SetParamValues(fmt.Sprint(id))
	c.Set("platformRoles", roles)
	c.Set("kcUserId", "kc-requestor")
	require.NoError(e.t, fn(c))
	return rec
}

func TestUpdateUserStatus_RejectAndValues(t *testing.T) {
	e := newStatusEnv(t)
	pending := e.user("kc-p1", model.UserStatusActive, false)

	// 지원하지 않는 값은 400, 바뀌는 것 없음 (이전에는 204 로 무시)
	for _, v := range []string{`{"status":"active"}`, `{"status":"inactive"}`, `{"status":""}`, `{}`, `{"status":"APPROVED"}`} {
		rec := e.call(e.h.UpdateUserStatus, pending, v, "admin")
		assert.Equal(t, http.StatusBadRequest, rec.Code, v)
		assert.Equal(t, model.UserStatusActive, e.status(pending))
		assert.False(t, e.kc.enabled["kc-p1"])
	}

	// web 승인 화면의 거절 값
	rec := e.call(e.h.UpdateUserStatus, pending, `{"status":"disabled"}`, "admin")
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, model.UserStatusRejected, e.status(pending))
	assert.False(t, e.kc.enabled["kc-p1"])
	rec = e.call(e.h.UpdateUserStatus, pending, `{"status":"rejected"}`, "platformAdmin")
	assert.Equal(t, http.StatusNoContent, rec.Code, "다시 거절해도 성공")

	// 승인된 사용자 거절은 409
	approved := e.user("kc-a1", model.UserStatusActive, true)
	rec = e.call(e.h.UpdateUserStatus, approved, `{"status":"disabled"}`, "admin")
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, model.UserStatusActive, e.status(approved))

	// 탈퇴 사용자 거절은 409
	w := e.user("kc-w1", model.UserStatusWithdrawn, false)
	rec = e.call(e.h.UpdateUserStatus, w, `{"status":"disabled"}`, "admin")
	assert.Equal(t, http.StatusConflict, rec.Code)

	// 거절했던 사용자 승인 → ACTIVE, Keycloak 활성
	rec = e.call(e.h.UpdateUserStatus, pending, `{"status":"approved"}`, "admin")
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, model.UserStatusActive, e.status(pending))
	assert.True(t, e.kc.enabled["kc-p1"])

	// 승인: 이미 승인된 사용자는 204, 비활성·탈퇴·탈퇴 신청 사용자는 409 이고 Keycloak 도 그대로
	rec = e.call(e.h.UpdateUserStatus, approved, `{"status":"approved"}`, "admin")
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	for _, c := range []struct {
		kc      string
		st      model.UserStatus
		enabled bool
	}{
		{"kc-ap-in", model.UserStatusInactive, false},
		{"kc-ap-wd", model.UserStatusWithdrawn, false},
		{"kc-ap-wr", model.UserStatusWithdrawalRequested, true},
	} {
		id := e.user(c.kc, c.st, c.enabled)
		rec := e.call(e.h.UpdateUserStatus, id, `{"status":"approved"}`, "admin")
		assert.Equal(t, http.StatusConflict, rec.Code, c.kc+" "+rec.Body.String())
		assert.Equal(t, c.st, e.status(id), c.kc)
		assert.Equal(t, c.enabled, e.kc.enabled[c.kc], c.kc)
	}

	// 권한: admin·platformAdmin 외 403
	p2 := e.user("kc-p2", model.UserStatusActive, false)
	rec = e.call(e.h.UpdateUserStatus, p2, `{"status":"disabled"}`, "viewer")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, model.UserStatusActive, e.status(p2))
}

func TestDeactivateActivate_StatusCodes(t *testing.T) {
	e := newStatusEnv(t)
	ok := e.user("kc-ok", model.UserStatusActive, true)

	// 권한: deactivate·activate 는 platformAdmin 만
	assert.Equal(t, http.StatusForbidden, e.call(e.h.DeactivateUser, ok, ``, "admin").Code)
	assert.Equal(t, model.UserStatusActive, e.status(ok))

	assert.Equal(t, http.StatusNoContent, e.call(e.h.DeactivateUser, ok, ``, "platformAdmin").Code)
	assert.Equal(t, model.UserStatusInactive, e.status(ok))
	assert.Equal(t, http.StatusBadRequest, e.call(e.h.DeactivateUser, ok, ``, "platformAdmin").Code, "이미 비활성: 기존과 같이 400")
	assert.Equal(t, http.StatusForbidden, e.call(e.h.ActivateUser, ok, ``, "admin").Code)
	assert.Equal(t, http.StatusNoContent, e.call(e.h.ActivateUser, ok, ``, "platformAdmin").Code)
	assert.Equal(t, model.UserStatusActive, e.status(ok))
	assert.True(t, e.kc.enabled["kc-ok"])

	for _, c := range []struct {
		kc      string
		st      model.UserStatus
		enabled bool
	}{
		{"kc-pend", model.UserStatusActive, false},
		{"kc-wd", model.UserStatusWithdrawn, false},
		{"kc-wr", model.UserStatusWithdrawalRequested, true},
		{"kc-rj", model.UserStatusRejected, false},
	} {
		id := e.user(c.kc, c.st, c.enabled)
		rec := e.call(e.h.DeactivateUser, id, ``, "platformAdmin")
		assert.Equal(t, http.StatusConflict, rec.Code, c.kc+" "+rec.Body.String())
		assert.Equal(t, http.StatusBadRequest, e.call(e.h.ActivateUser, id, ``, "platformAdmin").Code, c.kc)
		assert.Equal(t, c.st, e.status(id), c.kc)
		assert.Equal(t, c.enabled, e.kc.enabled[c.kc], c.kc)
	}
	assert.Equal(t, http.StatusNotFound, e.call(e.h.DeactivateUser, 99999, ``, "platformAdmin").Code)
}
