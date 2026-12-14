package service

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/m-cmp/mc-iam-manager/model"
)

// 대상 Role 쌍(사용자용)의 Keycloak 작업 (IAM-TECH-058 3단계).
// 쌍은 사용자용 SAML 클라이언트의 client role 이고 사용자용 교환 클라이언트(mciam-saml-issue)의 서비스 계정에 할당한다.
// IAM 이 만들거나 할당한 것만 지운다(기록의 RoleCreatedByIam·AssignedByIam, role id 가 같을 때만).

// samlPairKeycloak 쌍 작업 (테스트는 fake)
type samlPairKeycloak interface {
	// Ensure role 을 만들고(있으면 그대로) 서비스 계정에 할당한다. reason 은 등록하지 않은 이유, callErr 는 호출 실패
	Ensure(ctx context.Context, row *model.CspSamlRolePair, save func(*model.CspSamlRolePair) error) (reason, callErr error)
	// Problem 쌍이 Keycloak 에 제대로 있는지 확인한다(읽기만). 문제가 없으면 빈 문자열
	Problem(ctx context.Context, row *model.CspSamlRolePair) (string, error)
	// Remove IAM 이 할당했으면 할당을 풀고, IAM 이 만든 role 이면(id 가 같을 때만) 지운다
	Remove(ctx context.Context, row *model.CspSamlRolePair) error
	// PolicyWarning 사용자용 SAML 클라이언트의 교환 설정이 정상 조건과 다르면 안내 문구 (읽기만, 바꾸지 않는다)
	PolicyWarning(ctx context.Context, samlClientID string) (string, error)
}

type kcIssuePairs struct{}

// issueClients 사용자용 교환 클라이언트와 쌍의 SAML 클라이언트. 없으면 nil 과 이유
func issueClients(ctx context.Context, a *kcAdmin, samlClientID string) (exchange, saml *kcClientRep, reason error, err error) {
	if exchange, err = a.findClient(ctx, SamlExchangeClientIssue); err != nil {
		return nil, nil, nil, err
	}
	if saml, err = a.findClient(ctx, samlClientID); err != nil {
		return nil, nil, nil, err
	}
	switch {
	case exchange == nil:
		reason = fmt.Errorf("the user exchange client %s does not exist in Keycloak; run POST /api/setup/keycloak-saml first", SamlExchangeClientIssue)
	case saml == nil:
		reason = fmt.Errorf("the SAML client %q does not exist in Keycloak; create it (POST /api/setup/keycloak-saml configures the SAML client of the IdP config)", samlClientID)
	}
	return exchange, saml, reason, nil
}

func (kcIssuePairs) Ensure(ctx context.Context, row *model.CspSamlRolePair, save func(*model.CspSamlRolePair) error) (error, error) {
	a, err := newKcAdmin(ctx)
	if err != nil {
		return nil, err
	}
	exchange, saml, reason, err := issueClients(ctx, a, row.SamlClientID)
	if err != nil || reason != nil {
		return reason, err
	}
	return a.assignPair(ctx, row, exchange.ID, SamlExchangeClientIssue, saml.ID, save)
}

func (kcIssuePairs) Problem(ctx context.Context, row *model.CspSamlRolePair) (string, error) {
	a, err := newKcAdmin(ctx)
	if err != nil {
		return "", err
	}
	exchange, saml, reason, err := issueClients(ctx, a, row.SamlClientID)
	if err != nil {
		return "", err
	}
	if reason != nil {
		return reason.Error(), nil
	}
	role, err := a.lookupClientRole(ctx, "/clients/"+saml.ID+"/roles", row.Pair)
	if err != nil {
		return "", err
	}
	if role == nil {
		return "the role pair does not exist in Keycloak", nil
	}
	roles, _, err := a.serviceAccountRoles(ctx, exchange.ID, saml.ID)
	if err != nil {
		return "", err
	}
	if !hasRole(roles, row.Pair) {
		return fmt.Sprintf("the role pair is not assigned to the service account of %s", SamlExchangeClientIssue), nil
	}
	return "", nil
}

func (kcIssuePairs) Remove(ctx context.Context, row *model.CspSamlRolePair) error {
	if !row.AssignedByIam && !row.RoleCreatedByIam {
		return nil
	}
	a, err := newKcAdmin(ctx)
	if err != nil {
		return err
	}
	exchange, saml, _, err := issueClients(ctx, a, row.SamlClientID)
	if err != nil {
		return err
	}
	if saml == nil {
		return nil // SAML 클라이언트와 함께 role 도 없어졌다
	}
	role, err := a.lookupClientRole(ctx, "/clients/"+saml.ID+"/roles", row.Pair)
	if err != nil {
		return err
	}
	if role == nil {
		return nil
	}
	if row.AssignedByIam && exchange != nil {
		_, userPath, err := a.serviceAccountRoles(ctx, exchange.ID, saml.ID)
		if err != nil {
			return err
		}
		if err := a.do(ctx, "role unassignment", http.MethodDelete, userPath, []kcRoleRep{*role}, nil); err != nil && kcCallStatus(err) != http.StatusNotFound {
			return err
		}
	}
	// 관리자가 지우고 다시 만든 같은 이름의 role 은 지우지 않는다
	if row.RoleCreatedByIam && row.KeycloakRoleID != "" && role.ID == row.KeycloakRoleID {
		if err := a.do(ctx, "role deletion", http.MethodDelete, "/roles-by-id/"+url.PathEscape(role.ID), nil, nil); err != nil && kcCallStatus(err) != http.StatusNotFound {
			return err
		}
	}
	return nil
}

// lookupClientRole 이름이 정확히 같은 role. 없으면 nil
func (a *kcAdmin) lookupClientRole(ctx context.Context, rolesPath, name string) (*kcRoleRep, error) {
	const page = 100
	for first := 0; ; first += page {
		var roles []kcRoleRep
		if err := a.do(ctx, "role lookup", http.MethodGet, fmt.Sprintf("%s?first=%d&max=%d&search=%s", rolesPath, first, page, url.QueryEscape(name)), nil, &roles); err != nil {
			return nil, err
		}
		if roles == nil {
			return nil, &kcCallError{Op: "role lookup", Reason: "invalid response"}
		}
		for i := range roles {
			if roles[i].Name == name && roles[i].ID != "" {
				return &roles[i], nil
			}
		}
		if len(roles) < page {
			return nil, nil
		}
	}
}

func (kcIssuePairs) PolicyWarning(ctx context.Context, samlClientID string) (string, error) {
	a, err := newKcAdmin(ctx)
	if err != nil {
		return "", err
	}
	exchange, saml, reason, err := issueClients(ctx, a, samlClientID)
	if err != nil {
		return "", err
	}
	if reason != nil {
		return reason.Error(), nil
	}
	var perm struct {
		Enabled bool              `json:"enabled"`
		Scopes  map[string]string `json:"scopePermissions"`
	}
	if err := a.do(ctx, "client permission lookup", http.MethodGet, "/clients/"+saml.ID+"/management/permissions", nil, &perm); err != nil {
		return "", err
	}
	setupAdvice := "run POST /api/setup/keycloak-saml and follow its result"
	permID := perm.Scopes["token-exchange"]
	if !perm.Enabled || permID == "" {
		return fmt.Sprintf("the token-exchange permission of the SAML client %s is not enabled, so %s cannot exchange tokens; %s", samlClientID, SamlExchangeClientIssue, setupAdvice), nil
	}
	rm, err := a.findClient(ctx, "realm-management")
	if err != nil {
		return "", err
	}
	if rm == nil {
		return "", &kcCallError{Op: "realm-management client lookup", Reason: "client not found"}
	}
	authz := "/clients/" + rm.ID + "/authz/resource-server"
	var attached []kcPolicyRep
	if err := a.do(ctx, "exchange policy lookup", http.MethodGet, authz+"/policy/"+permID+"/associatedPolicies", nil, &attached); err != nil {
		return "", err
	}
	if len(attached) == 0 {
		return fmt.Sprintf("no exchange policy is attached to the token-exchange permission of the SAML client %s; %s", samlClientID, setupAdvice), nil
	}
	side := &samlSide{purpose: model.SamlPairPurposeIssue, exchangeID: SamlExchangeClientIssue, samlID: samlClientID, exchange: exchange, saml: saml}
	diffs, g, err := a.judgeIssuePolicy(ctx, side, authz, permID, attached)
	if err != nil || len(diffs) == 0 {
		return "", err
	}
	return fmt.Sprintf("the user token-exchange policy of the SAML client %s differs from the expected settings (case %s: %s); %s",
		samlClientID, g.Case, strings.Join(diffs, "; "), setupAdvice), nil
}
