package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/service"
	"gorm.io/gorm"
)

// KeycloakSamlSetupHandler Keycloak SAML 설정 핸들러
type KeycloakSamlSetupHandler struct {
	setupService *service.KeycloakSamlSetupService
	pairService  *service.SamlPairService
}

// NewKeycloakSamlSetupHandler 새 KeycloakSamlSetupHandler 인스턴스 생성
func NewKeycloakSamlSetupHandler(db *gorm.DB) *KeycloakSamlSetupHandler {
	return &KeycloakSamlSetupHandler{setupService: service.NewKeycloakSamlSetupService(db), pairService: service.NewSamlPairService(db)}
}

// SetupKeycloakSaml POST /api/setup/keycloak-saml (platformAdmin 전용)
// 없는 교환 클라이언트·SAML 클라이언트·교환 policy 만 만들고, 이미 있는 설정은 바꾸지 않고 다른 점만 알려준다.
// cspIdpConfigId 가 있으면 그 aws SAML Config 의 관리용 쌍도 등록한다. 실패한 뒤 다시 실행할 수 있다.
// 응답: 200 결과, 400 요청 값 오류, 404 Config 없음, 500 준비 실패, 502 중간 실패(그때까지의 결과 포함)
//
// @Summary Set up Keycloak for AWS SAML (management and user exchange)
// @Description Creates only what is missing: the exchange clients (mciam-saml-mgmt, mciam-saml-issue), the management and user SAML clients and their token-exchange policies. Existing clients, mappers, scopes and policies are never changed; differences are reported as needs_attention.
// @Description With cspIdpConfigId (an aws SAML IdP config with role_arn and saml_provider_arn), the management role pair is also registered for the management exchange client. A pair that cannot be confirmed is recorded as failed with the reason; pairs registered earlier are not removed.
// @Description The user exchange policy is checked: exactly one client policy (POSITIVE) used only by the user token-exchange permission, allowing mciam-saml-issue (optionally also the existing OIDC client). Otherwise the item is needs_attention with guidance (case A: add the client to the policy with its full value; case B: create a dedicated policy and replace the permission's policy list in one PUT; manual). The policy is not changed.
// @Description adminEventDetails is on, off or unknown; when admin event details are on, client secrets can be stored in the events. Secrets are never returned. Safe to run again after a failure.
// @Tags setup
// @Accept json
// @Produce json
// @Param request body model.SetupKeycloakSamlRequest false "cspIdpConfigId (optional)"
// @Success 200 {object} model.KeycloakSamlSetupResult "result: completed | needs_attention"
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Failure 502 {object} model.KeycloakSamlSetupResult "a Keycloak call failed; result failed with the results so far"
// @Security BearerAuth
// @Router /api/setup/keycloak-saml [post]
// @Id setupKeycloakSaml
func (h *KeycloakSamlSetupHandler) SetupKeycloakSaml(c echo.Context) error {
	var req model.SetupKeycloakSamlRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "Invalid request format"})
	}
	res, err := h.setupService.Setup(c.Request().Context(), &req)
	switch {
	case err == nil:
		return c.JSON(http.StatusOK, res)
	case res != nil:
		log.Printf("[ERROR] Keycloak SAML setup failed: %v", err)
		return c.JSON(http.StatusBadGateway, res)
	case errors.Is(err, service.ErrIdpConfigNotFound):
		return c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
	case service.IsIdpConfigRequestError(err):
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		log.Printf("[ERROR] Keycloak SAML setup failed: %v", err)
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "Failed to prepare the Keycloak SAML setup"})
	}
}

// SyncSamlRolePairs POST /api/setup/keycloak-saml/role-pairs/sync (platformAdmin 전용, IAM-TECH-058)
// DB 의 매핑·CspRole 로 있어야 할 사용자용 Role 쌍을 계산해 Keycloak 과 기록을 맞춘다.
// IAM 이 만든 쌍 중 더 이상 필요 없는 것만 지운다. dryRun 을 생략하면 바꾸지 않고 계획(할 일과 이유)만 돌려준다.
//
// @Summary Sync the user SAML role pairs with Keycloak
// @Description For AWS SAML CSP roles whose IdP config has saml_client_id (service account issuance), computes from the role mappings and CSP roles which role pairs (RoleARN,ProviderARN) must exist as client roles of the user SAML client assigned to mciam-saml-issue, and fixes Keycloak and the records.
// @Description Actions: create (mapped but no record), repair (record failed, or the role or assignment is missing in Keycloak), remove (the CSP role was deleted, or its ARN or SAML client changed), keep (the IdP config went back to the password grant), skip (cannot be decided or checked), none.
// @Description Only pairs that IAM created or assigned are removed. Pairs created by an administrator, hard-coded mappers and management pairs are not touched. dryRun is true by default and returns the plan with reasons only.
// @Tags setup
// @Accept json
// @Produce json
// @Param request body model.SamlPairSyncRequest false "dryRun (default true)"
// @Success 200 {object} model.SamlPairSyncResult
// @Failure 400 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Security BearerAuth
// @Router /api/setup/keycloak-saml/role-pairs/sync [post]
// @Id syncSamlRolePairs
func (h *KeycloakSamlSetupHandler) SyncSamlRolePairs(c echo.Context) error {
	var req model.SamlPairSyncRequest
	if c.Request().ContentLength != 0 {
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "Invalid request format"})
		}
	}
	res, err := h.pairService.Resync(req.IsDryRun())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, res)
}
