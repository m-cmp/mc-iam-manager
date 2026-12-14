package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/m-cmp/mc-iam-manager/model"
)

// Keycloak realm 의 세션 수명 조회·변경 (GET·PUT /api/setup/keycloak-session).
// 바꾸는 것은 SSO Session Idle 하나다. realm 전체를 다시 쓰지 않고 이 값만 보내므로 다른 설정은 바뀌지 않는다.

const keycloakSessionTimeout = 30 * time.Second

// keycloakSessionMu 같은 프로세스에서 확인과 쓰기가 섞이지 않게 한다
var keycloakSessionMu sync.Mutex

// ErrInvalidKeycloakSession 요청 값이 허용 범위를 벗어남 (핸들러는 400)
var ErrInvalidKeycloakSession = errors.New("invalid session settings")

// KeycloakSessionService realm 세션 수명 서비스
type KeycloakSessionService struct{}

// NewKeycloakSessionService 새 KeycloakSessionService 인스턴스 생성
func NewKeycloakSessionService() *KeycloakSessionService { return &KeycloakSessionService{} }

// Get realm 의 현재 값을 읽는다
func (s *KeycloakSessionService) Get(ctx context.Context) (*model.KeycloakSessionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, keycloakSessionTimeout)
	defer cancel()
	admin, err := newKcAdmin(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := admin.sessionSettings(ctx)
	if err != nil {
		return nil, err
	}
	return &model.KeycloakSessionResponse{KeycloakSessionSettings: *cur, Warnings: sessionWarnings(cur)}, nil
}

// UpdateSsoSessionIdle SSO Session Idle 을 바꾼다. access token 수명보다 길고 SSO Session Max 이하여야 한다.
// 쓴 뒤 다시 읽어 반영됐는지 확인한다. actor 는 변경 로그에 남길 사용자다
func (s *KeycloakSessionService) UpdateSsoSessionIdle(ctx context.Context, seconds int, actor string) (*model.UpdateKeycloakSessionResponse, error) {
	keycloakSessionMu.Lock()
	defer keycloakSessionMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, keycloakSessionTimeout)
	defer cancel()

	admin, err := newKcAdmin(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := admin.sessionSettings(ctx)
	if err != nil {
		return nil, err
	}
	if seconds <= cur.AccessTokenLifespan || seconds > cur.SsoSessionMaxLifespan {
		return nil, fmt.Errorf("%w: ssoSessionIdleTimeout must be longer than accessTokenLifespan (%d) and not longer than ssoSessionMaxLifespan (%d), got %d",
			ErrInvalidKeycloakSession, cur.AccessTokenLifespan, cur.SsoSessionMaxLifespan, seconds)
	}
	previous := cur.SsoSessionIdleTimeout
	changed := previous != seconds
	if changed {
		if err := admin.do(ctx, "realm session update", http.MethodPut, "", map[string]int{"ssoSessionIdleTimeout": seconds}, nil); err != nil {
			log.Printf("[ERROR] SSO Session Idle change failed: %d -> %d by %s: %v", previous, seconds, actor, err)
			return nil, err
		}
		if cur, err = admin.sessionSettings(ctx); err != nil {
			log.Printf("[ERROR] SSO Session Idle change not confirmed: %d -> %d by %s: %v", previous, seconds, actor, err)
			return nil, err
		}
		if cur.SsoSessionIdleTimeout != seconds {
			log.Printf("[ERROR] SSO Session Idle change not applied: %d -> %d by %s, current %d", previous, seconds, actor, cur.SsoSessionIdleTimeout)
			return nil, &kcCallError{Op: "realm session update", Reason: "the new value was not applied"}
		}
		log.Printf("[INFO] SSO Session Idle changed: %d -> %d by %s", previous, seconds, actor)
	}
	return &model.UpdateKeycloakSessionResponse{
		KeycloakSessionResponse:       model.KeycloakSessionResponse{KeycloakSessionSettings: *cur, Warnings: sessionWarnings(cur)},
		PreviousSsoSessionIdleTimeout: previous,
		Changed:                       changed,
	}, nil
}

// sessionSettings realm 에서 세션 수명을 읽는다. 필수 값이 없으면 0 으로 보지 않고 오류로 돌려준다
func (a *kcAdmin) sessionSettings(ctx context.Context) (*model.KeycloakSessionSettings, error) {
	const op = "realm session lookup"
	var rep model.KeycloakSessionSettings
	if err := a.do(ctx, op, http.MethodGet, "", nil, &rep); err != nil {
		return nil, err
	}
	if rep.AccessTokenLifespan <= 0 || rep.SsoSessionIdleTimeout <= 0 || rep.SsoSessionMaxLifespan <= 0 {
		return nil, &kcCallError{Op: op, Reason: "invalid response"}
	}
	return &rep, nil
}

// sessionWarnings refresh token 이 기대보다 짧아지는 설정을 알린다
func sessionWarnings(s *model.KeycloakSessionSettings) []string {
	warnings := []string{}
	if s.SsoSessionIdleTimeout <= s.AccessTokenLifespan {
		warnings = append(warnings, fmt.Sprintf("ssoSessionIdleTimeout (%d) is not longer than accessTokenLifespan (%d): an expired access token cannot be refreshed", s.SsoSessionIdleTimeout, s.AccessTokenLifespan))
	}
	if s.ClientSessionIdleTimeout > 0 && s.ClientSessionIdleTimeout < s.SsoSessionIdleTimeout {
		warnings = append(warnings, fmt.Sprintf("clientSessionIdleTimeout (%d) is shorter than ssoSessionIdleTimeout (%d): refresh tokens expire after the shorter one", s.ClientSessionIdleTimeout, s.SsoSessionIdleTimeout))
	}
	return warnings
}
