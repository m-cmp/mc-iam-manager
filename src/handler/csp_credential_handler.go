package handler

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"github.com/m-cmp/mc-iam-manager/service"
	"gorm.io/gorm"
)

// CspCredentialHandler CSP 임시 자격 증명 관련 핸들러
type CspCredentialHandler struct {
	credService     *service.CspCredentialService
	keycloakService service.KeycloakService // To get user ID from token
	userService     *service.UserService
}

// NewCspCredentialHandler 새 CspCredentialHandler 인스턴스 생성
func NewCspCredentialHandler(db *gorm.DB) *CspCredentialHandler {
	credService := service.NewCspCredentialService(db)
	keycloakService := service.NewKeycloakService() // Stateless
	userService := service.NewUserService(db)
	return &CspCredentialHandler{
		credService:     credService,
		keycloakService: keycloakService,
		userService:     userService,
	}
}

// GetTemporaryCredentials godoc
// @Summary Get temporary credentials
// @Description Get temporary credentials for CSP
// @Description AWS SAML: before issuing, the SAML provider is read with the management credential. 400 invalid_request when the provider does not exist in AWS; other check failures (e.g. AccessDenied) only log a warning.
// @Description AWS, GCP, Alibaba and Tencent SAML: 400 invalid_request when `saml_client_id` is not set on the CSP role (the IdP identifier is not used in its place), or when Keycloak confirms that the SAML client (exact clientId match) does not exist, or for AWS, Alibaba and Tencent that its Role mapper does not exist (GCP checks the client only). Keycloak login, lookup or response errors return 500.
// @Description region: the request `region` is used first, otherwise `account_info.region` of the CSP account the target CSP role belongs to. The response carries the used `region` and `regionSource` (request|account|default|none).
// @Description When neither is set, the CSP default region (Seoul) is used with regionSource `default` and a `warnings` entry: aws ap-northeast-2, tencent ap-seoul, alibaba ap-northeast-2. Other CSPs (e.g. gcp) proceed without a region (regionSource `none`). AWS calls the regional STS endpoint sts.{region}.amazonaws.com. 400 invalid_region for a malformed region.
// @Description Every response carries `authMethod` (OIDC|SAML|SECRET_KEY) and `longLived` (true only for SECRET_KEY: a stored long-lived credential with no expiration). OIDC and SAML responses carry `expiration`; SECRET_KEY responses have no `expiration` key.
// @Description SECRET_KEY: `credential` holds the stored credential in the CSP's own form; key names match the cb-tumblebug credential keys. Required IdP config keys per CSP: alibaba·tencent·ncp `access_key_id`, `secret_access_key` (also returned as `accessKeyId`, `secretAccessKey`; an aws SECRET_KEY config can no longer be saved, one stored earlier uses the same keys); gcp `service_account_key_json` (a service account JSON key with client_email, private_key, project_id); azure `tenant_id`, `client_id`, `client_secret`, `subscription_id`; nhn `identity_endpoint`, `username`, `password`, `domain_name`, `tenant_id`; kt·openstack the same with `project_id` instead of `tenant_id`. 400 invalid_request when a required key is missing or malformed. The CSP role's IdP/IAM identifiers are not used for SECRET_KEY.
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Security BearerAuth
// @Success 200 {object} model.CspCredentialResponse
// @Failure 400 {object} map[string]string "error, errorCode"
// @Router /api/workspaces/temporary-credentials [post]
// @Id mciamGetTemporaryCredentials
func (h *CspCredentialHandler) GetTemporaryCredentials(c echo.Context) error {
	// 1. Get values from context

	// tokenString, ok := ctx.Value(middleware.AccessTokenKey).(string)
	// if !ok {
	// 	return c.JSON(http.StatusUnauthorized, map[string]string{"error": "Access token not found in context"})
	// }

	// kcUserId, ok := ctx.Value(middleware.KcUserIdKey).(string)
	// if !ok {
	// 	return c.JSON(http.StatusUnauthorized, map[string]string{"error": "User ID not found in context"})
	// }

	// 2. Bind request body
	var req model.CspCredentialRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "Invalid request body: " + err.Error()})
	}

	// Validate request
	if req.WorkspaceID == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "workspaceId is required"})
	}
	if req.CspType == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "cspType is required"})
	}

	log.Printf("Request: %+v", req)

	kcUserId := c.Get("kcUserId").(string)

	// 1. Get User's Keycloak ID from OIDC Token
	user, err := h.userService.GetUserByKcID(c.Request().Context(), kcUserId)
	if err != nil {
		log.Printf("Error finding user by KcID %s: %v", kcUserId, err)
		return c.JSON(http.StatusNotFound, map[string]string{"error": "User not found"})
	}
	userID := user.ID

	// 2. Call the CspCredentialService with values from context
	credentials, err := h.credService.GetTemporaryCredentials(c.Request().Context(), userID, kcUserId, &req)
	if err != nil {
		log.Printf("Error: %v", err)
		// Handle specific errors from the service
		if errors.Is(err, service.ErrUserNotFound) || errors.Is(err, service.ErrWorkspaceNotFound) {
			return c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		}
		if errors.Is(err, service.ErrNoCspRoleMappingFound) || errors.Is(err, service.ErrNoWorkspaceRoleAssigned) {
			return c.JSON(http.StatusForbidden, map[string]string{"error": "No suitable CSP role mapping found for user in this workspace: " + err.Error()})
		}
		if errors.Is(err, repository.ErrAmbiguousCspRoleMapping) {
			return c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
		}
		if errors.Is(err, service.ErrUnsupportedCspType) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		// region 형식 오류 — STS 를 부르지 않았다 (IAM-BUG-065)
		if errors.Is(err, service.ErrInvalidRegion) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error(), "errorCode": "invalid_region"})
		}
		// 발급 사전 확인에서 provider 가 AWS 에 없다고 확인됨 — 설정 오류 (IAM-TECH-045 M2)
		if errors.Is(err, service.ErrCspProviderNotFound) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error(), "errorCode": "invalid_request"})
		}
		// SAML 발급에 필요한 설정이 없음 (saml_client_id, Keycloak SAML 클라이언트·Role mapper) — 설정 오류 (IAM-BUG-064).
		// Keycloak 로그인·조회 실패처럼 확인하지 못한 경우는 여기에 해당하지 않고 500 이다
		if errors.Is(err, service.ErrSAMLConfigMissing) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error(), "errorCode": "invalid_request"})
		}
		// SECRET_KEY Config 에 CSP 별 필수 키가 없거나 형식이 잘못됨 — 설정 오류
		if errors.Is(err, service.ErrSecretKeyConfigInvalid) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error(), "errorCode": "invalid_request"})
		}
		// Handle STS specific errors (e.g., access denied by AWS)
		if strings.Contains(err.Error(), "failed to assume AWS role") {
			// Provide a more generic error to the client for security
			return c.JSON(http.StatusForbidden, map[string]string{"error": "Failed to assume target CSP role. Check IAM policies and mappings."})
		}

		return c.JSON(http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("Failed to get temporary credentials: %v", err)})
	}

	// 4. Return the credentials
	return c.JSON(http.StatusOK, credentials)
}

// Removed placeholder ValidateTokenAndGetClaims function from handler

// ListCredentials godoc
// @Summary CSP 인증 정보 목록 조회
// @Description 모든 CSP 인증 정보 목록을 조회합니다
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Security BearerAuth
func (h *CspCredentialHandler) ListCredentials(c echo.Context) error {
	// Implementation of ListCredentials method
	return nil // Placeholder return, actual implementation needed
}

// GetCredentialByID godoc
// @Summary CSP 인증 정보 ID로 조회
// @Description 특정 CSP 인증 정보를 ID로 조회합니다
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Param id path string true "Credential ID"
// @Failure 404 {object} map[string]string "error: Credential not found"
// @Security BearerAuth
func (h *CspCredentialHandler) GetCredentialByID(c echo.Context) error {
	// Implementation of GetCredentialByID method
	return nil // Placeholder return, actual implementation needed
}

// CreateCredential godoc
// @Summary 새 CSP 인증 정보 생성
// @Description 새로운 CSP 인증 정보를 생성합니다
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Security BearerAuth
func (h *CspCredentialHandler) CreateCredential(c echo.Context) error {
	// Implementation of CreateCredential method
	return nil // Placeholder return, actual implementation needed
}

// UpdateCredential godoc
// @Summary CSP 인증 정보 업데이트
// @Description CSP 인증 정보를 업데이트합니다
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Param id path string true "Credential ID"
// @Failure 404 {object} map[string]string "error: Credential not found"
// @Security BearerAuth
func (h *CspCredentialHandler) UpdateCredential(c echo.Context) error {
	// Implementation of UpdateCredential method
	return nil // Placeholder return, actual implementation needed
}

// DeleteCredential godoc
// @Summary CSP 인증 정보 삭제
// @Description CSP 인증 정보를 삭제합니다
// @Tags csp-credentials
// @Accept json
// @Produce json
// @Param id path string true "Credential ID"
// @Success 204 "No Content"
// @Failure 401 {object} map[string]string "error: Unauthorized"
// @Failure 403 {object} map[string]string "error: Forbidden"
// @Failure 404 {object} map[string]string "error: Credential not found"
// @Security BearerAuth
func (h *CspCredentialHandler) DeleteCredential(c echo.Context) error {
	// Implementation of DeleteCredential method
	return nil // Placeholder return, actual implementation needed
}
