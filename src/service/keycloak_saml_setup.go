package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"gorm.io/gorm"
)

// Keycloak SAML 설정 (IAM-TECH-058, POST /api/setup/keycloak-saml).
// 없는 것만 만든다. 이미 있는 클라이언트·mapper·scope·교환 policy 는 고치거나 지우지 않고 다른 점만 알려준다.
// 중간에 실패해도 다시 실행하면 빠진 것부터 이어서 만든다.

const (
	samlRoleAttribute        = "https://aws.amazon.com/SAML/Attributes/Role"
	samlSessionNameAttribute = "https://aws.amazon.com/SAML/Attributes/RoleSessionName"
	awsSamlAcsURL            = "https://signin.aws.amazon.com/saml"
	useRefreshTokenAttribute = "client_credentials.use_refresh_token"

	maxKeycloakRoleNameLength  = 255
	maxSamlPairsPerServiceUser = 100

	keycloakSamlSetupTimeout = 2 * time.Minute
)

// keycloakSamlSetupMu 같은 프로세스에서 설정이 동시에 실행되지 않게 한다
var keycloakSamlSetupMu sync.Mutex

// ErrIdpConfigNotFound 요청한 IdP Config 가 없음 (핸들러는 404)
var ErrIdpConfigNotFound = errors.New("IdP config not found")

// KeycloakSamlSetupService Keycloak SAML 설정 서비스
type KeycloakSamlSetupService struct {
	configs  *CspIdpConfigService
	pairRepo *repository.CspSamlRolePairRepository
}

// NewKeycloakSamlSetupService 새 KeycloakSamlSetupService 인스턴스 생성
func NewKeycloakSamlSetupService(db *gorm.DB) *KeycloakSamlSetupService {
	return &KeycloakSamlSetupService{
		configs:  NewCspIdpConfigService(db, NewKeycloakService()),
		pairRepo: repository.NewCspSamlRolePairRepository(db),
	}
}

// samlSide 용도별 교환 클라이언트와 SAML 클라이언트
type samlSide struct {
	purpose, exchangeID, samlID string
	exchange, saml              *kcClientRep
	// matches 클라이언트와 교환 policy 가 모두 기대와 같다
	matches bool
}

// Setup 설정을 실행한다. Keycloak 호출이 실패하면 그때까지의 결과(Result=failed)와 오류를 함께 돌려준다
func (s *KeycloakSamlSetupService) Setup(ctx context.Context, req *model.SetupKeycloakSamlRequest) (*model.KeycloakSamlSetupResult, error) {
	keycloakSamlSetupMu.Lock()
	defer keycloakSamlSetupMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, keycloakSamlSetupTimeout)
	defer cancel()

	cfg, err := s.targetConfig(req)
	if err != nil {
		return nil, err
	}
	mgmt := &samlSide{purpose: model.SamlPairPurposeManagement, exchangeID: SamlExchangeClientManagement, samlID: cfg.Config[configKeyManagementSamlClient], matches: true}
	issue := &samlSide{purpose: model.SamlPairPurposeIssue, exchangeID: SamlExchangeClientIssue, samlID: cfg.Config[configKeyUserSamlClient], matches: true}
	res := &model.KeycloakSamlSetupResult{
		Result: model.SamlSetupCompleted, AdminEventDetails: "unknown",
		ManagementSamlClientID: mgmt.samlID, UserSamlClientID: issue.samlID,
		Items: []*model.KeycloakSamlSetupItem{}, Warnings: []string{},
	}
	if err := s.run(ctx, cfg, mgmt, issue, res); err != nil {
		res.Result = model.SamlSetupFailed
		res.Error = err.Error()
		return res, err
	}
	return res, nil
}

// targetConfig 요청한 Config(없으면 빈 Config)에 클라이언트 기본값을 채운 사본. DB 의 Config 는 바꾸지 않는다
func (s *KeycloakSamlSetupService) targetConfig(req *model.SetupKeycloakSamlRequest) (*model.CspIdpConfig, error) {
	cfg := &model.CspIdpConfig{AuthMethod: model.AuthMethodSAML, CspAccount: &model.CspAccount{CspType: "aws"}}
	if req != nil && req.CspIdpConfigID != nil {
		stored, err := s.configs.cspIdpConfigRepo.GetByID(*req.CspIdpConfigID)
		if err != nil {
			return nil, err
		}
		if stored == nil {
			return nil, fmt.Errorf("%w with ID: %d", ErrIdpConfigNotFound, *req.CspIdpConfigID)
		}
		if !isAwsSamlConfig(stored) {
			return nil, idpConfigRequestErrorf("IdP config %d is not an aws SAML config", stored.ID)
		}
		for _, key := range []string{"role_arn", "saml_provider_arn"} {
			if idpConfigValue(stored, key) == "" {
				return nil, idpConfigRequestErrorf("IdP config %d has no %s; set it before registering the management pair", stored.ID, key)
			}
		}
		*cfg = *stored
	}
	values := map[string]string{configKeyManagementSamlClient: defaultManagementSamlClient, configKeyUserSamlClient: awsSamlClientIDExample}
	for k, v := range cfg.Config {
		if strings.TrimSpace(v) != "" {
			values[k] = v
		}
	}
	cfg.Config = values
	if err := s.configs.validateSamlClients(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (s *KeycloakSamlSetupService) run(ctx context.Context, cfg *model.CspIdpConfig, mgmt, issue *samlSide, res *model.KeycloakSamlSetupResult) error {
	admin, err := newKcAdmin(ctx)
	if err != nil {
		return err
	}
	// 클라이언트를 만들기 전에 확인한다
	checkAdminEventDetails(ctx, admin, res)

	sides := []*samlSide{mgmt, issue}
	for _, side := range sides {
		if side.exchange, err = admin.ensureClient(ctx, side, "exchange_client", exchangeClientSpec(side.exchangeID), res); err != nil {
			return err
		}
	}
	for _, side := range sides {
		if side.saml, err = admin.ensureClient(ctx, side, "saml_client", samlClientSpec(side.samlID), res); err != nil {
			return err
		}
	}
	for _, side := range sides {
		if err := admin.ensureExchangePolicy(ctx, side, res); err != nil {
			return err
		}
	}
	if cfg.ID == 0 {
		return nil
	}
	return s.registerManagementPair(ctx, admin, cfg, mgmt, issue, res)
}

func addSetupWarning(res *model.KeycloakSamlSetupResult, format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	res.Warnings = append(res.Warnings, msg)
	log.Printf("[WARN] Keycloak SAML setup: %s", msg)
}

// addSetupItem 결과를 남긴다. 다른 점이 있으면 needs_attention 이고, 그 쪽에는 쌍을 등록하지 않는다
func addSetupItem(res *model.KeycloakSamlSetupResult, side *samlSide, kind, name, result string, diffs []string) {
	if diffs == nil {
		diffs = []string{}
	}
	if len(diffs) > 0 {
		result = model.SamlSetupNeedsAttention
		res.Result = model.SamlSetupNeedsAttention
		side.matches = false
	}
	res.Items = append(res.Items, &model.KeycloakSamlSetupItem{Kind: kind, Name: name, Purpose: side.purpose, Result: result, Differences: diffs})
}

// checkAdminEventDetails 관리 이벤트의 상세 기록을 확인한다(읽기만 한다). 켜져 있으면 클라이언트 secret 이 이벤트에 남을 수 있다
func checkAdminEventDetails(ctx context.Context, admin *kcAdmin, res *model.KeycloakSamlSetupResult) {
	var ev struct {
		Details *bool `json:"adminEventsDetailsEnabled"`
	}
	err := admin.do(ctx, "admin event settings lookup", http.MethodGet, "/events/config", nil, &ev)
	switch {
	case err != nil || ev.Details == nil:
		addSetupWarning(res, "확인하지 못함: could not read the Keycloak admin event settings. If admin event details are on, client secrets can be stored in the events")
	case *ev.Details:
		res.AdminEventDetails = "on"
		addSetupWarning(res, "Keycloak admin event details (Include representation) are on, so client secrets can be stored in the events. This setup does not change the setting")
	default:
		res.AdminEventDetails = "off"
	}
}

// exchangeClientSpec 교환 클라이언트. secret 은 보내지 않고 Keycloak 이 만들게 한다
func exchangeClientSpec(clientID string) map[string]interface{} {
	return map[string]interface{}{
		"clientId": clientID, "protocol": "openid-connect", "enabled": true, "publicClient": false,
		"serviceAccountsEnabled": true, "directAccessGrantsEnabled": false,
		"standardFlowEnabled": false, "implicitFlowEnabled": false, "fullScopeAllowed": false,
		"attributes": map[string]string{useRefreshTokenAttribute: "true"},
	}
}

// samlClientSpec AWS 용 SAML 클라이언트.
// mapper 와 빈 기본 scope 를 한 요청에 넣어, 중간에 실패해도 role_list scope 가 붙은 채로 남지 않게 한다
func samlClientSpec(clientID string) map[string]interface{} {
	return map[string]interface{}{
		"clientId": clientID, "protocol": "saml", "enabled": true, "fullScopeAllowed": false,
		"redirectUris": []string{awsSamlAcsURL}, "adminUrl": awsSamlAcsURL, "baseUrl": awsSamlAcsURL,
		"defaultClientScopes": []string{}, "optionalClientScopes": []string{},
		"attributes": samlClientAttributes(),
		"protocolMappers": []map[string]interface{}{
			{"name": "aws-role-list", "protocol": "saml", "protocolMapper": "saml-role-list-mapper", "config": map[string]string{
				"attribute.name": samlRoleAttribute, "attribute.nameformat": "URI Reference", "single": "true"}},
			{"name": "aws-role-session-name", "protocol": "saml", "protocolMapper": "saml-user-property-mapper", "config": map[string]string{
				"user.attribute": "username", "attribute.name": samlSessionNameAttribute, "attribute.nameformat": "URI Reference"}},
		},
	}
}

func samlClientAttributes() map[string]string {
	return map[string]string{
		"saml.assertion.signature": "true", "saml.server.signature": "true", "saml.client.signature": "false",
		"saml.authnstatement": "true", "saml_name_id_format": "persistent", "saml_force_name_id_format": "true",
		"saml.signature.algorithm": "RSA_SHA256",
	}
}

// ensureClient 없으면 만들고, 만든 뒤에도 다시 읽어 기대한 값과 비교한다
func (a *kcAdmin) ensureClient(ctx context.Context, side *samlSide, kind string, spec map[string]interface{}, res *model.KeycloakSamlSetupResult) (*kcClientRep, error) {
	clientID, _ := spec["clientId"].(string)
	client, err := a.findClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	result := model.SamlSetupItemUnchanged
	if client == nil {
		if err := a.do(ctx, "client creation", http.MethodPost, "/clients", spec, nil); err != nil {
			return nil, err
		}
		result = model.SamlSetupItemCreated
		if client, err = a.findClient(ctx, clientID); err != nil {
			return nil, err
		}
		if client == nil {
			return nil, &kcCallError{Op: "client lookup after creation", Reason: "client not found"}
		}
	}
	diffs := exchangeClientDiffs(client)
	if kind == "saml_client" {
		diffs = samlClientDiffs(client)
	}
	addSetupItem(res, side, kind, clientID, result, diffs)
	return client, nil
}

func diffBool(diffs []string, name string, got, want bool) []string {
	if got != want {
		return append(diffs, fmt.Sprintf("%s is %t (expected %t)", name, got, want))
	}
	return diffs
}

// exchangeClientDiffs 항목 이름과 켜짐/꺼짐만 알려준다
func exchangeClientDiffs(c *kcClientRep) []string {
	var d []string
	if c.Protocol != "openid-connect" {
		d = append(d, "protocol is not openid-connect")
	}
	d = diffBool(d, "enabled", c.Enabled, true)
	d = diffBool(d, "publicClient", c.PublicClient, false)
	d = diffBool(d, "serviceAccountsEnabled", c.ServiceAccountsEnabled, true)
	d = diffBool(d, "directAccessGrantsEnabled", c.DirectAccessGrantsEnabled, false)
	d = diffBool(d, "standardFlowEnabled", c.StandardFlowEnabled, false)
	d = diffBool(d, "implicitFlowEnabled", c.ImplicitFlowEnabled, false)
	d = diffBool(d, "fullScopeAllowed", c.FullScopeAllowed, false)
	if c.Attributes[useRefreshTokenAttribute] != "true" {
		d = append(d, useRefreshTokenAttribute+" is not true")
	}
	return d
}

func samlClientDiffs(c *kcClientRep) []string {
	var d []string
	if c.Protocol != "saml" {
		d = append(d, "protocol is not saml")
	}
	d = diffBool(d, "enabled", c.Enabled, true)
	d = diffBool(d, "fullScopeAllowed", c.FullScopeAllowed, false)
	if c.AdminURL != awsSamlAcsURL {
		d = append(d, "adminUrl is not "+awsSamlAcsURL)
	}
	var attrs []string
	for k, want := range samlClientAttributes() {
		if c.Attributes[k] != want {
			attrs = append(attrs, fmt.Sprintf("attribute %s is not %s", k, want))
		}
	}
	sort.Strings(attrs)
	d = append(d, attrs...)
	for _, scope := range c.DefaultClientScopes {
		d = append(d, fmt.Sprintf("default client scope %q is assigned", scope))
	}
	var roleList, sessionName bool
	for _, m := range c.ProtocolMappers {
		attr := m.Config["attribute.name"]
		switch {
		case attr == samlRoleAttribute && m.ProtocolMapper == "saml-role-list-mapper" && m.Config["single"] == "true" && !roleList:
			roleList = true
		case attr == samlRoleAttribute:
			d = append(d, fmt.Sprintf("mapper %q (%s) also sets the AWS Role attribute or is not single; switch it manually after the role pairs are ready", m.Name, m.ProtocolMapper))
		case attr == samlSessionNameAttribute && m.ProtocolMapper == "saml-user-property-mapper" && m.Config["user.attribute"] == "username" && !sessionName:
			sessionName = true
		case attr == samlSessionNameAttribute:
			d = append(d, fmt.Sprintf("mapper %q (%s) sets RoleSessionName differently", m.Name, m.ProtocolMapper))
		case m.ProtocolMapper == "saml-role-list-mapper" || m.ProtocolMapper == "saml-hardcode-role-mapper" || m.ProtocolMapper == "saml-role-name-mapper":
			d = append(d, fmt.Sprintf("mapper %q (%s) can change the roles in the assertion", m.Name, m.ProtocolMapper))
		}
	}
	if !roleList {
		d = append(d, "no role list mapper (single=true) for the AWS Role attribute")
	}
	if !sessionName {
		d = append(d, "no username mapper for RoleSessionName")
	}
	return d
}

type kcPolicyRep struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Logic   string   `json:"logic"`
	Clients []string `json:"clients"`
}

// ensureExchangePolicy SAML 클라이언트로의 토큰 교환을 교환 클라이언트 하나에만 허용한다.
// 연결된 policy 가 없을 때만 만들어 연결한다. 다른 policy 가 있으면 추가하지 않는다:
// permission 의 decisionStrategy 가 UNANIMOUS 이면 policy 를 추가하는 것만으로 기존 발급이 막힐 수 있다.
func (a *kcAdmin) ensureExchangePolicy(ctx context.Context, side *samlSide, res *model.KeycloakSamlSetupResult) error {
	type permissions struct {
		Enabled bool              `json:"enabled"`
		Scopes  map[string]string `json:"scopePermissions"`
	}
	path := "/clients/" + side.saml.ID + "/management/permissions"
	var perm permissions
	if err := a.do(ctx, "client permission lookup", http.MethodGet, path, nil, &perm); err != nil {
		return err
	}
	if !perm.Enabled {
		if err := a.do(ctx, "client permission setup", http.MethodPut, path, map[string]bool{"enabled": true}, &perm); err != nil {
			return err
		}
	}
	permID := perm.Scopes["token-exchange"]
	if permID == "" {
		return &kcCallError{Op: "client permission lookup", Reason: "no token-exchange permission"}
	}
	rm, err := a.findClient(ctx, "realm-management")
	if err != nil {
		return err
	}
	if rm == nil {
		return &kcCallError{Op: "realm-management client lookup", Reason: "client not found"}
	}
	authz := "/clients/" + rm.ID + "/authz/resource-server"
	add := func(result string, diffs []string) {
		addSetupItem(res, side, "exchange_policy", side.samlID, result, diffs)
	}

	var attached []kcPolicyRep
	if err := a.do(ctx, "exchange policy lookup", http.MethodGet, authz+"/policy/"+permID+"/associatedPolicies", nil, &attached); err != nil {
		return err
	}
	// 사용자용은 기존 발급(OIDC 클라이언트)과 함께 쓸 수 있는지 판정하고, 다르면 바꾸는 방법을 알려준다. policy 는 바꾸지 않는다
	if side.purpose == model.SamlPairPurposeIssue && len(attached) > 0 {
		diffs, guidance, err := a.judgeIssuePolicy(ctx, side, authz, permID, attached)
		if err != nil {
			return err
		}
		addSetupItem(res, side, "exchange_policy", side.samlID, model.SamlSetupItemUnchanged, diffs)
		res.Items[len(res.Items)-1].Guidance = guidance
		return nil
	}
	if len(attached) == 1 {
		diffs, err := a.exchangePolicyDiffs(ctx, authz, attached[0], side.exchange.ID)
		if err != nil {
			return err
		}
		add(model.SamlSetupItemUnchanged, diffs)
		return nil
	}
	if len(attached) > 1 {
		names := make([]string, 0, len(attached))
		for _, p := range attached {
			names = append(names, fmt.Sprintf("%q", p.Name))
		}
		add("", []string{fmt.Sprintf("several exchange policies are attached (%s); switch them manually so that only %s is allowed", strings.Join(names, ", "), side.exchangeID)})
		return nil
	}

	// 이전 실행에서 policy 만 만들고 연결하지 못했을 수 있으므로 같은 이름의 policy 를 먼저 찾는다
	name := "mciam-saml-exchange-" + side.exchangeID
	policy, err := a.findClientPolicy(ctx, authz, name)
	if err != nil {
		return err
	}
	if policy == nil {
		policy = &kcPolicyRep{}
		if err := a.do(ctx, "exchange policy creation", http.MethodPost, authz+"/policy/client",
			map[string]interface{}{"name": name, "logic": "POSITIVE", "clients": []string{side.exchange.ID}}, policy); err != nil {
			return err
		}
		if policy.ID == "" {
			return &kcCallError{Op: "exchange policy creation", Reason: "invalid response"}
		}
	}
	diffs, err := a.exchangePolicyDiffs(ctx, authz, *policy, side.exchange.ID)
	if err != nil {
		return err
	}
	if len(diffs) > 0 {
		add("", append(diffs, "the policy was not attached"))
		return nil
	}
	permPath := authz + "/permission/scope/" + permID
	var current map[string]interface{}
	if err := a.do(ctx, "exchange permission lookup", http.MethodGet, permPath, nil, &current); err != nil {
		return err
	}
	if current == nil {
		return &kcCallError{Op: "exchange permission lookup", Reason: "invalid response"}
	}
	current["policies"] = []string{policy.ID}
	if err := a.do(ctx, "exchange policy attachment", http.MethodPut, permPath, current, nil); err != nil {
		return err
	}
	add(model.SamlSetupItemCreated, nil)
	return nil
}

// findClientPolicy 이름이 정확히 같은 client policy. 없으면 nil
func (a *kcAdmin) findClientPolicy(ctx context.Context, authz, name string) (*kcPolicyRep, error) {
	var list []kcPolicyRep
	if err := a.do(ctx, "exchange policy lookup", http.MethodGet, authz+"/policy/client?first=0&max=100&name="+url.QueryEscape(name), nil, &list); err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, nil
}

// exchangePolicyDiffs policy 가 exchangeUUID 클라이언트 하나만 허용하는지 확인한다
func (a *kcAdmin) exchangePolicyDiffs(ctx context.Context, authz string, p kcPolicyRep, exchangeUUID string) ([]string, error) {
	if p.Type != "" && p.Type != "client" {
		return []string{fmt.Sprintf("exchange policy %q is a %s policy, not a client policy; switch it manually", p.Name, p.Type)}, nil
	}
	var detail kcPolicyRep
	if err := a.do(ctx, "exchange policy lookup", http.MethodGet, authz+"/policy/client/"+p.ID, nil, &detail); err != nil {
		return nil, err
	}
	if detail.Logic != "POSITIVE" || len(detail.Clients) != 1 || detail.Clients[0] != exchangeUUID {
		return []string{fmt.Sprintf("exchange policy %q does not allow exactly the expected exchange client (%d clients, logic %s); switch it manually", detail.Name, len(detail.Clients), detail.Logic)}, nil
	}
	return nil, nil
}

var (
	awsRoleArnPattern         = regexp.MustCompile(`^arn:(aws[a-z-]*):iam::(\d{12}):role/[\w+=.@/-]+$`)
	awsSamlProviderArnPattern = regexp.MustCompile(`^arn:(aws[a-z-]*):iam::(\d{12}):saml-provider/[\w.-]+$`)
)

// checkSamlPair Keycloak 을 부르기 전에 쌍을 확인한다. 쉼표는 쌍의 구분자라서 ARN 에 허용하지 않는다
func checkSamlPair(roleArn, providerArn string) error {
	role, provider := awsRoleArnPattern.FindStringSubmatch(roleArn), awsSamlProviderArnPattern.FindStringSubmatch(providerArn)
	switch {
	case role == nil:
		return errors.New("the role ARN is invalid or contains a character that cannot be used in a role pair")
	case provider == nil:
		return errors.New("the SAML provider ARN is invalid")
	case role[1] != provider[1] || role[2] != provider[2]:
		return errors.New("the role and the SAML provider are in different AWS accounts or partitions")
	case len(roleArn)+1+len(providerArn) > maxKeycloakRoleNameLength:
		return fmt.Errorf("the role pair is %d characters, over the Keycloak limit of %d; use shorter role or provider names",
			len(roleArn)+1+len(providerArn), maxKeycloakRoleNameLength)
	}
	return nil
}

// registerManagementPair Config 의 관리용 쌍을 관리용 서비스 계정에만 등록하고 상태를 남긴다
func (s *KeycloakSamlSetupService) registerManagementPair(ctx context.Context, admin *kcAdmin, cfg *model.CspIdpConfig, mgmt, issue *samlSide, res *model.KeycloakSamlSetupResult) error {
	pair := cfg.Config["role_arn"] + "," + cfg.Config["saml_provider_arn"]
	rows, err := s.pairRepo.ListByOwner(model.SamlPairOwnerIdpConfig, cfg.ID)
	if err != nil {
		return err
	}
	for _, old := range rows {
		if old.SamlClientID != mgmt.samlID || old.Pair != pair {
			addSetupWarning(res, "an earlier management pair of IdP config %d remains (record %d, %s); it was not removed", cfg.ID, old.ID, old.Status)
			res.Result = model.SamlSetupNeedsAttention
		}
	}
	row, err := s.pairRepo.Find(model.SamlPairOwnerIdpConfig, cfg.ID, mgmt.samlID, pair)
	if err != nil {
		return err
	}
	if row == nil {
		row = &model.CspSamlRolePair{OwnerType: model.SamlPairOwnerIdpConfig, OwnerID: cfg.ID, SamlClientID: mgmt.samlID, Pair: pair}
	}
	row.Purpose, row.ExchangeClientID = mgmt.purpose, mgmt.exchangeID
	row.Status, row.LastError = model.SamlPairPending, ""
	if err := s.pairRepo.Save(row); err != nil {
		return err
	}

	reason := checkSamlPair(cfg.Config["role_arn"], cfg.Config["saml_provider_arn"])
	if reason == nil && !mgmt.matches {
		reason = errors.New("the management clients or exchange policy differ from the expected settings; no role pair was added or changed")
	}
	var callErr error
	if reason == nil {
		reason, callErr = admin.applyManagementPair(ctx, row, mgmt, issue, s.pairRepo.Save)
	}
	row.Status = model.SamlPairApplied
	if callErr != nil {
		row.Status, row.LastError = model.SamlPairFailed, callErr.Error()
	} else if reason != nil {
		row.Status, row.LastError = model.SamlPairFailed, reason.Error()
		res.Result = model.SamlSetupNeedsAttention
		addSetupWarning(res, "the management pair of IdP config %d could not be confirmed: %s", cfg.ID, row.LastError)
	}
	// 이미 등록된 쌍은 자동으로 지우지 않으므로, 남아 있을 수 있으면 관리자가 확인하게 한다
	if row.Status == model.SamlPairFailed && row.KeycloakRoleID != "" {
		addSetupWarning(res, "a role pair registered earlier may still exist in Keycloak and is not removed automatically (record %d, SAML client %s, exchange client %s); check its role and assignment, and remove them manually if they are not needed",
			row.ID, row.SamlClientID, row.ExchangeClientID)
	}
	res.ManagementPair = &model.KeycloakSamlSetupPair{Pair: row.Pair, Status: row.Status, LastError: row.LastError,
		RoleCreatedByIam: row.RoleCreatedByIam, AssignedByIam: row.AssignedByIam}
	if err := s.pairRepo.Save(row); err != nil {
		return errors.Join(callErr, err)
	}
	return callErr
}

type kcRoleRep struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func hasRole(roles []kcRoleRep, name string) bool {
	for _, r := range roles {
		if r.Name == name {
			return true
		}
	}
	return false
}

// applyManagementPair 사용자용 서비스 계정이 관리용 쌍을 갖고 있지 않은지 확인한 뒤 관리용 서비스 계정에 쌍을 할당한다.
// IAM 이 만들거나 할당한 기록은 바로 저장한다. 만든 뒤 id 를 읽지 못하면 IAM 이 만든 것으로 기록하지 않는다(나중에 지우지 않는 쪽이 안전하다).
func (a *kcAdmin) applyManagementPair(ctx context.Context, row *model.CspSamlRolePair, mgmt, issue *samlSide, save func(*model.CspSamlRolePair) error) (reason, callErr error) {
	// 사용자용 서비스 계정이 관리용 쌍을 (그룹이나 composite 로도) 갖고 있으면 등록하지 않는다
	issueRoles, _, err := a.serviceAccountRoles(ctx, issue.exchange.ID, mgmt.saml.ID)
	if err != nil {
		return nil, err
	}
	if len(issueRoles) > 0 {
		return fmt.Errorf("the service account of %s has %d roles of the management SAML client; remove them first", issue.exchangeID, len(issueRoles)), nil
	}
	return a.assignPair(ctx, row, mgmt.exchange.ID, mgmt.exchangeID, mgmt.saml.ID, save)
}

// assignPair 쌍 role 을 만들고(있으면 그대로 사용) 교환 클라이언트의 서비스 계정에 할당한다 (관리용·사용자용 공통).
// 첫 번째 값은 등록하지 않은 이유, 두 번째 값은 호출 실패다.
func (a *kcAdmin) assignPair(ctx context.Context, row *model.CspSamlRolePair, exchangeUUID, exchangeID, samlUUID string, save func(*model.CspSamlRolePair) error) (reason, callErr error) {
	saRoles, userPath, err := a.serviceAccountRoles(ctx, exchangeUUID, samlUUID)
	if err != nil {
		return nil, err
	}
	assigned := hasRole(saRoles, row.Pair)
	if !assigned && len(saRoles) >= maxSamlPairsPerServiceUser {
		return fmt.Errorf("the service account of %s already has %d role pairs (limit %d)", exchangeID, len(saRoles), maxSamlPairsPerServiceUser), nil
	}

	rolesPath := "/clients/" + samlUUID + "/roles"
	created := false
	err = a.do(ctx, "role creation", http.MethodPost, rolesPath, map[string]string{"name": row.Pair}, nil)
	if err == nil {
		created = true
	} else if kcCallStatus(err) != http.StatusConflict {
		return nil, err
	}
	role, err := a.findClientRole(ctx, rolesPath, row.Pair)
	if err != nil {
		return nil, err
	}
	// 저장된 id 와 다르면 관리자가 다시 만든 role 이다
	same := row.KeycloakRoleID == role.ID
	row.RoleCreatedByIam = created || (same && row.RoleCreatedByIam)
	row.AssignedByIam = same && assigned && row.AssignedByIam
	row.KeycloakRoleID = role.ID
	if err := save(row); err != nil {
		return nil, err
	}
	if assigned {
		return nil, nil
	}
	if err := a.do(ctx, "role assignment", http.MethodPost, userPath, []kcRoleRep{*role}, nil); err != nil {
		return nil, err
	}
	row.AssignedByIam = true
	return nil, nil
}

// serviceAccountRoles 서비스 계정이 가진 samlUUID 클라이언트의 role(그룹·composite 포함)과 할당 경로
func (a *kcAdmin) serviceAccountRoles(ctx context.Context, exchangeUUID, samlUUID string) ([]kcRoleRep, string, error) {
	var user struct {
		ID string `json:"id"`
	}
	if err := a.do(ctx, "service account lookup", http.MethodGet, "/clients/"+exchangeUUID+"/service-account-user", nil, &user); err != nil {
		return nil, "", err
	}
	if user.ID == "" {
		return nil, "", &kcCallError{Op: "service account lookup", Reason: "invalid response"}
	}
	path := "/users/" + user.ID + "/role-mappings/clients/" + samlUUID
	var roles []kcRoleRep
	if err := a.do(ctx, "service account role lookup", http.MethodGet, path+"/composite", nil, &roles); err != nil {
		return nil, "", err
	}
	if roles == nil {
		return nil, "", &kcCallError{Op: "service account role lookup", Reason: "invalid response"}
	}
	return roles, path, nil
}

// findClientRole 이름이 정확히 같은 role. 이름에 '/' 가 있어 경로(%2F) 대신 검색으로 찾는다. 없으면 오류
func (a *kcAdmin) findClientRole(ctx context.Context, rolesPath, name string) (*kcRoleRep, error) {
	role, err := a.lookupClientRole(ctx, rolesPath, name)
	if err != nil {
		return nil, err
	}
	if role == nil {
		return nil, &kcCallError{Op: "role lookup", Reason: "role not found"}
	}
	return role, nil
}
