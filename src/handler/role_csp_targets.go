package handler

import (
	"fmt"
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/service"
	"github.com/m-cmp/mc-iam-manager/util"
)

// 여정 1: Master Role 저장 시 대상 CSP Role 처리 (IAM-BUG-043, IAM-TECH-045 M1)
// Master Role 을 먼저 저장하고, 대상 CSP Role 은 항목별로 처리한다. 실패한 항목은 매핑만 빠지고 응답에 결과·경고로 남는다.

// cspRoleResult cspRoleResults[] 한 건
type cspRoleResult struct {
	CspRoleName string               `json:"cspRoleName"`
	CspType     string               `json:"cspType"`
	AuthMethod  constants.AuthMethod `json:"authMethod"`
	Result      string               `json:"result"`
	CspRoleID   uint                 `json:"cspRoleId,omitempty"`
	ErrorCode   string               `json:"errorCode,omitempty"` // invalid_request | protected | csp_error
	Error       string               `json:"error,omitempty"`
	// SamlPair 서비스 계정 방식 SAML Role 의 사용자용 Role 쌍 반영 결과 (IAM-TECH-058). 실패해도 매핑은 성공이다
	SamlPair *model.SamlPairOutcome `json:"samlPair,omitempty"`
}

// syncSamlPair 사용자용 Role 쌍을 맞춘다. DB 오류도 매핑을 실패로 바꾸지 않고 warnings 로 알린다
func (h *RoleHandler) syncSamlPair(cspRoleID uint) (*model.SamlPairOutcome, []string) {
	if h.samlPairs == nil {
		return nil, nil
	}
	pair, warnings, err := h.samlPairs.SyncRolePair(cspRoleID)
	if err != nil {
		log.Printf("[WARN] CSP role %d: SAML role pair sync failed: %v", cspRoleID, err)
		warnings = append(warnings, fmt.Sprintf("CSP role %d: the SAML role pair could not be checked: %v; retry with POST /api/setup/keycloak-saml/role-pairs/sync", cspRoleID, err))
	}
	return pair, warnings
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// roleSaveResponse Master Role 저장 응답. 역할 필드는 그대로 두고 cspRoleResults·warnings 를 덧붙인다.
type roleSaveResponse struct {
	*model.RoleMaster
	CspRoleResults []cspRoleResult `json:"cspRoleResults"`
	Warnings       []string        `json:"warnings"`
}

func newRoleSaveResponse(role *model.RoleMaster) *roleSaveResponse {
	return &roleSaveResponse{RoleMaster: role, CspRoleResults: []cspRoleResult{}, Warnings: []string{}}
}

func cspRoleKey(name, cspType string, authMethod constants.AuthMethod) string {
	if authMethod == "" {
		authMethod = constants.AuthMethodOIDC
	}
	return fmt.Sprintf("%s|%s|%s", cspType, name, authMethod)
}

// precheckCspRoleRequests Master Role 을 저장하기 전에 요청 값만 검사한다.
//   - cspRoles 가 있으면 roleTypes 에 csp 가 있어야 한다 (csp Sub 가 있어야 CSP 역할로 동작한다)
//   - cspRoleName 이 비면 400 (자동 명명 없음)
//
// 통과하면 이름을 mciam- 기준으로 정규화해 둔다.
func precheckCspRoleRequests(roleTypes []constants.IAMRoleType, reqs []model.CreateCspRoleRequest) error {
	if len(reqs) > 0 && !hasRoleType(roleTypes, constants.RoleTypeCSP) {
		return fmt.Errorf("cspRoles requires roleType %q: a role acts as a CSP role only with a csp sub", constants.RoleTypeCSP)
	}
	seen := map[string]bool{}
	for i := range reqs {
		name, err := service.NormalizeTargetCspRoleName(reqs[i].CspRoleName)
		if err != nil {
			return fmt.Errorf("cspRoles[%d]: %v", i, err)
		}
		if reqs[i].CspType == "" {
			return fmt.Errorf("cspRoles[%d]: cspType is required", i)
		}
		reqs[i].CspRoleName = name
		key := cspRoleKey(name, reqs[i].CspType, reqs[i].AuthMethod)
		if seen[key] {
			return fmt.Errorf("cspRoles[%d]: duplicate CSP role %s (%s)", i, name, reqs[i].CspType)
		}
		seen[key] = true
	}
	return nil
}

func hasRoleType(roleTypes []constants.IAMRoleType, target constants.IAMRoleType) bool {
	for _, rt := range roleTypes {
		if rt == target {
			return true
		}
	}
	return false
}

// unmapAllCspRoles csp Sub 가 없어진 역할의 CSP 매핑을 모두 해제하고 unmapped 로 알린다.
// (csp Sub 가 없으면 CSP 역할로 동작하지 않으므로 매핑을 남기지 않는다)
func (h *RoleHandler) unmapAllCspRoles(roleID uint, resp *roleSaveResponse) error {
	existing, err := h.roleService.ListRoleCspMappings(roleID)
	if err != nil {
		return err
	}
	h.applyCspRoleTargets(roleID, nil, existing, true, "", resp)
	return nil
}

// cspRoleErrorStatus CspRole 서비스 오류의 HTTP 상태: 관리용 Role 보호 409, 요청 오류 400, 그 외 500
func cspRoleErrorStatus(err error) int {
	switch {
	case service.IsCspRoleProtectedError(err):
		return http.StatusConflict
	case service.IsCspRoleRequestError(err):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func failedCspRoleResult(r cspRoleResult, err error) cspRoleResult {
	r.Result = service.TargetResultFailed
	r.Error = err.Error()
	switch {
	case service.IsCspRoleProtectedError(err):
		r.ErrorCode = "protected"
	case service.IsCspRoleRequestError(err):
		r.ErrorCode = "invalid_request"
	default:
		r.ErrorCode = "csp_error"
	}
	// cspRoleId 는 레코드가 남는 csp_error 에만 둔다 (failed 레코드 id. 다시 저장하면 이 레코드를 이어받는다).
	// invalid_request·protected 는 레코드를 만들지 않으므로 비운다
	if r.ErrorCode != "csp_error" {
		r.CspRoleID = 0
	}
	return r
}

// applyCspRoleTargets 요청한 대상 CSP Role 을 Master Role 에 매핑한다.
//   - existing: 이미 걸린 매핑. 요청에도 있으면 unchanged, removeMissing 이면 요청에 없는 것은 해제(unmapped)
//   - 새 항목: ResolveTargetCspRole(DB → AWS 등록 또는 생성 → 매핑 검증) 후 매핑. 실패하면 failed, 매핑 없음
func (h *RoleHandler) applyCspRoleTargets(roleID uint, reqs []model.CreateCspRoleRequest, existing []service.RoleCspMapping, removeMissing bool, description string, resp *roleSaveResponse) {
	requested := map[string]bool{}
	for _, r := range reqs {
		requested[cspRoleKey(r.CspRoleName, r.CspType, r.AuthMethod)] = true
	}
	current := map[string]service.RoleCspMapping{}
	for _, m := range existing {
		current[cspRoleKey(m.CspRoleName, m.CspType, m.AuthMethod)] = m
	}

	if removeMissing {
		for key, m := range current {
			if requested[key] {
				continue
			}
			r := cspRoleResult{CspRoleName: m.CspRoleName, CspType: m.CspType, AuthMethod: m.AuthMethod, CspRoleID: m.CspRoleID, Result: service.TargetResultUnmapped}
			if err := h.roleService.DeleteRoleCspRoleMapping(roleID, m.CspRoleID, m.AuthMethod); err != nil {
				r = failedCspRoleResult(r, fmt.Errorf("failed to remove mapping: %w", err))
				resp.Warnings = append(resp.Warnings, fmt.Sprintf("%s: %s", m.CspRoleName, r.Error))
			}
			resp.CspRoleResults = append(resp.CspRoleResults, r)
		}
	}

	for i := range reqs {
		req := reqs[i]
		authMethod := req.AuthMethod
		if authMethod == "" {
			authMethod = constants.AuthMethodOIDC
		}
		r := cspRoleResult{CspRoleName: req.CspRoleName, CspType: req.CspType, AuthMethod: authMethod}

		if m, ok := current[cspRoleKey(req.CspRoleName, req.CspType, authMethod)]; ok {
			// 기존 매핑이 관리용 Role 이면(부트스트랩 9-4 등으로 남은 매핑) 유지하지 않고 해제하고 protected 로 알린다
			if gerr := h.cspRoleService.GuardNotManagementRole(m.CspRoleName, m.IamIdentifier, "mapped"); gerr != nil {
				r.CspRoleID = m.CspRoleID
				if derr := h.roleService.DeleteRoleCspRoleMapping(roleID, m.CspRoleID, m.AuthMethod); derr != nil {
					r = failedCspRoleResult(r, fmt.Errorf("failed to remove management role mapping: %w", derr))
				} else {
					r = failedCspRoleResult(r, fmt.Errorf("%w (existing mapping removed)", gerr))
				}
				log.Printf("[WARN] role %d: existing mapping to management role %s removed: %v", roleID, m.CspRoleName, gerr)
				resp.Warnings = append(resp.Warnings, fmt.Sprintf("%s: not mapped: %s", req.CspRoleName, r.Error))
				resp.CspRoleResults = append(resp.CspRoleResults, r)
				continue
			}
			r.CspRoleID, r.Result = m.CspRoleID, service.TargetResultUnchanged
			// 다시 저장하면 쌍도 다시 맞춘다
			var warnings []string
			r.SamlPair, warnings = h.syncSamlPair(m.CspRoleID)
			resp.Warnings = append(resp.Warnings, warnings...)
			resp.CspRoleResults = append(resp.CspRoleResults, r)
			continue
		}

		role, result, err := h.cspRoleService.ResolveTargetCspRole(&req)
		if role != nil {
			r.CspRoleID = role.ID
		}
		if err == nil {
			err = h.roleService.AddCspRolesMapping(&model.CreateRoleMasterCspRoleMappingRequest{
				RoleID:      util.UintToString(roleID),
				CspRoleID:   util.UintToString(role.ID),
				AuthMethod:  authMethod,
				Description: description,
			})
			if err != nil {
				err = fmt.Errorf("failed to map CSP role: %w", err)
			}
		}
		if err != nil {
			r = failedCspRoleResult(r, err)
			log.Printf("[WARN] role %d: CSP role %s (%s) not mapped: %v", roleID, req.CspRoleName, req.CspType, err)
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("%s: not mapped: %s", req.CspRoleName, r.Error))
		} else {
			r.Result = result
			var warnings []string
			r.SamlPair, warnings = h.syncSamlPair(role.ID)
			resp.Warnings = append(resp.Warnings, warnings...)
		}
		resp.CspRoleResults = append(resp.CspRoleResults, r)
	}
}

// checkCspRolesRequest POST /roles/csp/check 요청
type checkCspRolesRequest struct {
	CspRoles []model.CreateCspRoleRequest `json:"cspRoles"`
}

// CheckCspRoles godoc
// @Summary Check target CSP roles
// @Description 대상 CSP Role 이 IAM(DB)·CSP 에 있는지만 확인한다. DB·CSP 에 쓰지 않는다.
// @Description exists_in_db·exists_in_csp 인 aws Role 에는 trustPolicy(신뢰 정책 판정)를 붙인다: 소속 IdP Config 로 만든 기대값(Federated·Action·aud, OIDC·SAML)과 AWS 실제 신뢰 정책 비교.
// @Description trustPolicy.status: ok | missing | mismatch | not_found | error, statements[] 인증 방식별 판정, extra[] IAM 이 쓰지 않은 statement(정보성). 판정이 나빠도 항목 status 는 바뀌지 않는다.
// @Tags roles
// @Accept json
// @Produce json
// @Param request body checkCspRolesRequest true "cspRoles (cspRoleName, cspType, authMethod, cspIdpConfigId)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} map[string]string
// @Security BearerAuth
// @Router /api/roles/csp/check [post]
// @Id checkCspRoles
func (h *RoleHandler) CheckCspRoles(c echo.Context) error {
	var req checkCspRolesRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "Invalid request format"})
	}
	if len(req.CspRoles) == 0 {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "cspRoles is required"})
	}
	results := make([]service.CspRoleCheckResult, 0, len(req.CspRoles))
	for _, r := range req.CspRoles {
		results = append(results, h.cspRoleService.CheckTargetCspRole(r))
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"results": results})
}
