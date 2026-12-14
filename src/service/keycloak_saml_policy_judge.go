package service

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/model"
)

// 사용자용 SAML 클라이언트의 token-exchange permission 판정 (IAM-TECH-058, 설계 문서 12·14절).
// 정상: permission 에 policy 1개, client·POSITIVE, 사용자용 permission 에서만 쓰임,
// 허용 클라이언트는 사용자용 교환 클라이언트 하나이거나 설정된 기존 OIDC 클라이언트를 더한 둘.
// 정상이 아니면 무엇이 다른지와 바꾸는 방법(경우 A·B)을 돌려준다. 바꾸는 것은 관리자가 한다.

const (
	policyCaseAdd    = "A"
	policyCaseSplit  = "B"
	policyCaseManual = "manual"
)

// legacyOidcClientID 기존 password grant 발급이 쓰는 OIDC 클라이언트 (설정값)
func legacyOidcClientID() string {
	if config.KC == nil {
		return ""
	}
	return config.KC.OIDCClientName
}

func (a *kcAdmin) judgeIssuePolicy(ctx context.Context, side *samlSide, authz, permID string, attached []kcPolicyRep) ([]string, *model.KeycloakSamlPolicyGuidance, error) {
	legacyName := legacyOidcClientID()
	issueUUID := side.exchange.ID
	g := &model.KeycloakSamlPolicyGuidance{PermissionID: permID}
	rerun := "run POST /api/setup/keycloak-saml again and check that this item is unchanged"
	allowedText := side.exchangeID
	if legacyName != "" {
		allowedText = side.exchangeID + " (and " + legacyName + " if the existing password grant issuance must keep working)"
	}

	if len(attached) != 1 {
		names := make([]string, 0, len(attached))
		for _, p := range attached {
			names = append(names, fmt.Sprintf("%q", p.Name))
		}
		g.Case = policyCaseManual
		g.Steps = []string{
			fmt.Sprintf("leave exactly one client policy (logic POSITIVE) on the token-exchange permission of %s that allows %s", side.samlID, allowedText),
			"change the policy list with one PUT of the full permission value; with UNANIMOUS a policy added next to the current one refuses the new client until the old one is removed",
			rerun,
		}
		return []string{fmt.Sprintf("%d exchange policies are attached (%s); expected exactly one", len(attached), strings.Join(names, ", "))}, g, nil
	}

	p := attached[0]
	g.PolicyID, g.PolicyName = p.ID, p.Name
	if p.Type != "" && p.Type != "client" {
		g.Case = policyCaseManual
		g.Steps = []string{fmt.Sprintf("replace the %s policy with a client policy (logic POSITIVE) that allows %s, in one PUT of the full permission value", p.Type, allowedText), rerun}
		return []string{fmt.Sprintf("exchange policy %q is a %s policy, not a client policy", p.Name, p.Type)}, g, nil
	}
	var detail kcPolicyRep
	if err := a.do(ctx, "exchange policy lookup", http.MethodGet, authz+"/policy/client/"+url.PathEscape(p.ID), nil, &detail); err != nil {
		return nil, nil, err
	}
	var deps []kcPolicyRep
	if err := a.do(ctx, "exchange policy usage lookup", http.MethodGet, authz+"/policy/"+url.PathEscape(p.ID)+"/dependentPolicies", nil, &deps); err != nil {
		return nil, nil, err
	}
	if deps == nil {
		return nil, nil, &kcCallError{Op: "exchange policy usage lookup", Reason: "invalid response"}
	}
	for _, d := range deps {
		if d.ID != permID {
			g.SharedWith = append(g.SharedWith, d.Name)
		}
	}
	sort.Strings(g.SharedWith)

	hasIssue, hasLegacy := false, false
	var unknown []string
	for _, uuid := range detail.Clients {
		name, err := a.clientIDByUUID(ctx, uuid)
		if err != nil {
			return nil, nil, err
		}
		g.AllowedClients = append(g.AllowedClients, name)
		switch {
		case uuid == issueUUID:
			hasIssue = true
		case legacyName != "" && name == legacyName:
			hasLegacy = true
		default:
			unknown = append(unknown, name)
		}
	}

	var diffs []string
	if detail.Logic != "POSITIVE" {
		diffs = append(diffs, fmt.Sprintf("exchange policy %q has logic %s (expected POSITIVE)", p.Name, detail.Logic))
	}
	if !hasIssue {
		diffs = append(diffs, fmt.Sprintf("exchange policy %q does not allow %s", p.Name, side.exchangeID))
	}
	if len(g.SharedWith) > 0 {
		diffs = append(diffs, fmt.Sprintf("exchange policy %q is also used by %d other permissions (%s); adding a client to it would allow the exchange to them too",
			p.Name, len(g.SharedWith), strings.Join(g.SharedWith, ", ")))
	}
	if len(unknown) > 0 && len(g.SharedWith) == 0 {
		diffs = append(diffs, fmt.Sprintf("exchange policy %q also allows %s", p.Name, strings.Join(unknown, ", ")))
	}
	if len(diffs) == 0 {
		return nil, nil, nil
	}

	newClients := []string{side.exchangeID}
	if hasLegacy {
		newClients = append(newClients, legacyName)
	}
	switch {
	case detail.Logic == "POSITIVE" && len(g.SharedWith) > 0:
		g.Case, g.AddClients = policyCaseSplit, newClients
		// 예시 이름이 지금 policy 이름과 같으면 만들 수 없으므로 다른 이름을 권한다 (policy 이름은 realm 안에서 겹칠 수 없다)
		newName := "mciam-saml-exchange-" + side.exchangeID
		if newName == p.Name {
			newName += "-only"
		}
		g.Steps = []string{
			fmt.Sprintf("create a client policy (logic POSITIVE) with a new name, for example %q, that allows %s", newName, strings.Join(newClients, " and ")),
			fmt.Sprintf("GET the token-exchange permission %s of %s and PUT it back with the full value and policies set to only the new policy, in one request; do not attach the new policy next to %q (with UNANIMOUS the new client is refused until the old one is removed)", permID, side.samlID, p.Name),
			fmt.Sprintf("leave %q as it is for the other permissions", p.Name),
			rerun,
		}
	case detail.Logic == "POSITIVE" && len(unknown) == 0 && !hasIssue:
		g.Case, g.AddClients = policyCaseAdd, []string{side.exchangeID}
		g.Steps = []string{
			fmt.Sprintf("GET the client policy %s (%q) and keep every value (name, description, logic, decisionStrategy, clients)", p.ID, p.Name),
			fmt.Sprintf("PUT the full value with %s added to clients; sending only some fields removes values such as the description", side.exchangeID),
			rerun,
		}
	default:
		g.Case = policyCaseManual
		g.Steps = []string{
			fmt.Sprintf("make the policy of the token-exchange permission of %s a client policy (logic POSITIVE) used only by this permission that allows %s", side.samlID, allowedText),
			"if other permissions use it, create a separate policy and replace the policy list in one PUT of the full permission value",
			rerun,
		}
	}
	return diffs, g, nil
}

// clientIDByUUID Keycloak 클라이언트 UUID 의 clientId. 지워진 클라이언트면 UUID 를 그대로 쓴다
func (a *kcAdmin) clientIDByUUID(ctx context.Context, uuid string) (string, error) {
	var c kcClientRep
	err := a.do(ctx, "client lookup", http.MethodGet, "/clients/"+url.PathEscape(uuid), nil, &c)
	if kcCallStatus(err) == http.StatusNotFound {
		return uuid, nil
	}
	if err != nil {
		return "", err
	}
	if c.ClientID == "" {
		return uuid, nil
	}
	return c.ClientID, nil
}
