package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/service"
)

// KeycloakSessionHandler Keycloak realm 세션 수명 핸들러
type KeycloakSessionHandler struct {
	sessionService *service.KeycloakSessionService
}

// NewKeycloakSessionHandler 새 KeycloakSessionHandler 인스턴스 생성
func NewKeycloakSessionHandler() *KeycloakSessionHandler {
	return &KeycloakSessionHandler{sessionService: service.NewKeycloakSessionService()}
}

// GetKeycloakSession GET /api/setup/keycloak-session (platformAdmin 전용)
//
// @Summary Get Keycloak session lifetimes
// @Description Returns the token and session lifetimes (seconds) of the IAM realm. clientSessionIdleTimeout and clientSessionMaxLifespan are 0 when they follow the SSO session values. warnings lists settings that make refresh tokens expire earlier than expected.
// @Tags setup
// @Produce json
// @Success 200 {object} model.KeycloakSessionResponse
// @Failure 401 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 502 {object} map[string]string "Keycloak call failed (keycloak_error)"
// @Security BearerAuth
// @Router /api/setup/keycloak-session [get]
// @Id getKeycloakSession
func (h *KeycloakSessionHandler) GetKeycloakSession(c echo.Context) error {
	res, err := h.sessionService.Get(c.Request().Context())
	if err != nil {
		return keycloakSessionError(c, err)
	}
	return c.JSON(http.StatusOK, res)
}

// UpdateKeycloakSession PUT /api/setup/keycloak-session (platformAdmin 전용)
// SSO Session Idle 만 바꾼다. 다른 필드를 보내면 무시하지 않고 400 으로 거절한다
//
// @Summary Change the Keycloak SSO Session Idle
// @Description Changes only ssoSessionIdleTimeout (seconds) of the IAM realm; any other field is rejected with 400. The value must be longer than accessTokenLifespan and not longer than ssoSessionMaxLifespan.
// @Description It applies to every user of the realm from the next login or refresh; tokens issued before keep their expiry. changed is false when the value was already set. Each change is written to the server log with the user who made it.
// @Tags setup
// @Accept json
// @Produce json
// @Param request body model.UpdateKeycloakSessionRequest true "ssoSessionIdleTimeout (seconds)"
// @Success 200 {object} model.UpdateKeycloakSessionResponse
// @Failure 400 {object} map[string]string "invalid_request"
// @Failure 401 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 502 {object} map[string]string "Keycloak call failed or the change could not be confirmed (keycloak_error)"
// @Security BearerAuth
// @Router /api/setup/keycloak-session [put]
// @Id updateKeycloakSession
func (h *KeycloakSessionHandler) UpdateKeycloakSession(c echo.Context) error {
	var req model.UpdateKeycloakSessionRequest
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.SsoSessionIdleTimeout == nil || dec.Decode(&struct{}{}) != io.EOF {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "send only ssoSessionIdleTimeout as an integer number of seconds", "errorCode": "invalid_request"})
	}
	actor, _ := c.Get("kcUserId").(string)
	if actor == "" {
		actor = "unknown"
	}
	res, err := h.sessionService.UpdateSsoSessionIdle(c.Request().Context(), *req.SsoSessionIdleTimeout, "kcUserId="+actor)
	if err != nil {
		return keycloakSessionError(c, err)
	}
	return c.JSON(http.StatusOK, res)
}

func keycloakSessionError(c echo.Context, err error) error {
	if errors.Is(err, service.ErrInvalidKeycloakSession) {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error(), "errorCode": "invalid_request"})
	}
	log.Printf("[ERROR] Keycloak session settings: %v", err)
	return c.JSON(http.StatusBadGateway, map[string]string{"error": "Failed to read or change the Keycloak session settings", "errorCode": "keycloak_error"})
}
