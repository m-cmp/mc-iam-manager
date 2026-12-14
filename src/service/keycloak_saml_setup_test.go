package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	testKcSecretMarker = "SECRET-MARKER"
	testMgmtRoleArn    = "arn:aws:iam::000000000000:role/mgmt"
	testSamlProvider   = "arn:aws:iam::000000000000:saml-provider/kc"
	testMgmtPair       = testMgmtRoleArn + "," + testSamlProvider
)

// statefulKeycloak 설정에 쓰는 관리 API 만 흉내 내고, 만든 것을 기억한다
type statefulKeycloak struct {
	mu       sync.Mutex
	seq      int
	clients  map[string]map[string]interface{} // id → 설정
	perms    map[string]bool                   // SAML 클라이언트 id → 권한 켜짐
	policies map[string]map[string]interface{}
	attached map[string][]string            // permission id → policy id
	roles    map[string][]kcRoleRep         // 클라이언트 id → role
	assigned map[string]map[string][]string // 서비스 계정 → 클라이언트 id → role 이름
	events   string                         // events/config 응답. 비어 있으면 500
	calls    []string                       // 쓰기와 events 조회 순서
	writes   int
	// failAt 번째 쓰기를 실패시킨다. applied 가 true 이면 반영한 뒤 응답만 실패한다
	failAt  int
	applied bool
}

func newStatefulKeycloak(t *testing.T) *statefulKeycloak {
	t.Helper()
	k := &statefulKeycloak{clients: map[string]map[string]interface{}{}, perms: map[string]bool{}, policies: map[string]map[string]interface{}{},
		attached: map[string][]string{}, roles: map[string][]kcRoleRep{}, assigned: map[string]map[string][]string{}, events: `{"adminEventsDetailsEnabled":false}`}
	k.clients["rm"] = map[string]interface{}{"id": "rm", "clientId": "realm-management"}
	srv := httptest.NewServer(k)
	prev := config.KC
	t.Cleanup(func() { config.KC = prev; srv.Close() })
	config.KC = &config.KeycloakConfig{Realm: "saml-test", Host: srv.URL, Client: gocloak.NewClient(srv.URL)}
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN", "admin")
	t.Setenv("MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD", "pw")
	return k
}

func (k *statefulKeycloak) id(prefix string) string {
	k.seq++
	return fmt.Sprintf("%s%d", prefix, k.seq)
}

func (k *statefulKeycloak) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token") {
		_, _ = w.Write([]byte(`{"access_token":"fake","expires_in":60}`))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/admin/realms/saml-test")
	var body interface{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.Method != http.MethodGet || path == "/events/config" {
		k.calls = append(k.calls, r.Method+" "+path)
	}
	if r.Method != http.MethodGet {
		k.writes++
		if k.writes == k.failAt {
			if k.applied {
				k.handle(r, path, body)
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"` + testKcSecretMarker + `"}`))
			return
		}
	}
	status, out := k.handle(r, path, body)
	w.WriteHeader(status)
	if out != nil {
		_ = json.NewEncoder(w).Encode(out)
	}
}

func (k *statefulKeycloak) handle(r *http.Request, path string, body interface{}) (int, interface{}) {
	p := strings.Split(strings.Trim(path, "/"), "/")
	get := r.Method == http.MethodGet
	obj, _ := body.(map[string]interface{})
	switch {
	case path == "/events/config" && get:
		if k.events == "" {
			return 500, nil
		}
		return 200, json.RawMessage(k.events)
	case path == "/clients" && get:
		out := []interface{}{}
		for _, c := range k.clients {
			if c["clientId"] == r.URL.Query().Get("clientId") {
				out = append(out, c)
			}
		}
		return 200, out
	case path == "/clients":
		for _, c := range k.clients {
			if c["clientId"] == obj["clientId"] {
				return 409, nil
			}
		}
		id := k.id("c")
		obj["id"], obj["secret"] = id, testKcSecretMarker
		k.clients[id] = obj
		return 201, nil
	case len(p) == 2 && p[0] == "clients" && get:
		if c, ok := k.clients[p[1]]; ok {
			return 200, c
		}
		return 404, nil
	case len(p) == 4 && p[2] == "management":
		if !get {
			k.perms[p[1]] = true
		}
		return 200, map[string]interface{}{"enabled": k.perms[p[1]], "scopePermissions": map[string]string{"token-exchange": "perm-" + p[1]}}
	case len(p) == 3 && p[2] == "service-account-user":
		return 200, map[string]string{"id": "sa-" + p[1]}
	case len(p) == 3 && p[2] == "roles" && get:
		out := []kcRoleRep{}
		for _, role := range k.roles[p[1]] {
			if strings.Contains(role.Name, r.URL.Query().Get("search")) {
				out = append(out, role)
			}
		}
		return 200, out
	case len(p) == 3 && p[2] == "roles":
		name := obj["name"].(string)
		if hasRole(k.roles[p[1]], name) {
			return 409, nil
		}
		k.roles[p[1]] = append(k.roles[p[1]], kcRoleRep{ID: k.id("r"), Name: name})
		return 201, nil
	case p[0] == "users" && get:
		out := []kcRoleRep{}
		for _, name := range k.assigned[p[1]][p[4]] {
			out = append(out, kcRoleRep{ID: "x", Name: name})
		}
		return 200, out
	case p[0] == "users":
		for _, role := range body.([]interface{}) {
			k.assign(p[1], p[4], role.(map[string]interface{})["name"].(string))
		}
		return 204, nil
	}
	authz := strings.TrimPrefix(path, "/clients/rm/authz/resource-server")
	p = strings.Split(strings.Trim(authz, "/"), "/")
	switch {
	case strings.HasSuffix(authz, "/dependentPolicies"):
		out := []interface{}{}
		for perm, ids := range k.attached {
			for _, id := range ids {
				if id == p[1] {
					out = append(out, map[string]interface{}{"id": perm, "name": "token-exchange.permission.client." + strings.TrimPrefix(perm, "perm-")})
				}
			}
		}
		return 200, out
	case strings.HasSuffix(authz, "/associatedPolicies"):
		out := []interface{}{}
		for _, id := range k.attached[p[1]] {
			pol := k.policies[id]
			out = append(out, map[string]interface{}{"id": id, "name": pol["name"], "type": pol["type"]})
		}
		return 200, out
	case authz == "/policy/client" && get:
		out := []interface{}{}
		for _, pol := range k.policies {
			if strings.Contains(pol["name"].(string), r.URL.Query().Get("name")) {
				out = append(out, pol)
			}
		}
		return 200, out
	case authz == "/policy/client":
		id := k.id("p")
		obj["id"], obj["type"] = id, "client"
		k.policies[id] = obj
		return 201, obj
	case strings.HasPrefix(authz, "/policy/client/"):
		return 200, k.policies[p[2]]
	case strings.HasPrefix(authz, "/permission/scope/") && get:
		return 200, map[string]string{"id": p[2], "decisionStrategy": "UNANIMOUS"}
	case strings.HasPrefix(authz, "/permission/scope/"):
		k.attached[p[2]] = nil
		for _, id := range obj["policies"].([]interface{}) {
			k.attached[p[2]] = append(k.attached[p[2]], id.(string))
		}
		return 201, nil
	}
	return http.StatusTeapot, nil
}

func (k *statefulKeycloak) assign(user, client, role string) {
	if k.assigned[user] == nil {
		k.assigned[user] = map[string][]string{}
	}
	k.assigned[user][client] = append(k.assigned[user][client], role)
}

func (k *statefulKeycloak) uuid(clientID string) string {
	for id, c := range k.clients {
		if c["clientId"] == clientID {
			return id
		}
	}
	return ""
}

// snapshot id 와 관계없이 비교할 수 있게 이름으로 바꾼 전체 상태
func (k *statefulKeycloak) snapshot() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	names := map[string]string{}
	for id, c := range k.clients {
		names[id] = c["clientId"].(string)
	}
	var out []string
	for id, c := range k.clients {
		cp := map[string]interface{}{}
		for key, v := range c {
			if key != "id" {
				cp[key] = v
			}
		}
		b, _ := json.Marshal(cp)
		out = append(out, "client "+string(b), fmt.Sprintf("perm %s %v", names[id], k.perms[id]))
		for _, role := range k.roles[id] {
			out = append(out, "role "+names[id]+" "+role.Name)
		}
		for _, pid := range k.attached["perm-"+id] {
			out = append(out, fmt.Sprintf("attached %s %v", names[id], k.policies[pid]["name"]))
		}
		for cid, roles := range k.assigned["sa-"+id] {
			out = append(out, fmt.Sprintf("assigned %s %s %v", names[id], names[cid], roles))
		}
	}
	for _, pol := range k.policies {
		var allowed []string
		for _, c := range pol["clients"].([]interface{}) {
			allowed = append(allowed, names[c.(string)])
		}
		out = append(out, fmt.Sprintf("policy %v %v %v", pol["name"], pol["logic"], allowed))
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func newSamlSetupService(t *testing.T) (*KeycloakSamlSetupService, *gorm.DB, *model.CspIdpConfig) {
	t.Helper()
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspSamlRolePair{}))
	account := &model.CspAccount{Name: "a", CspType: "aws"}
	require.NoError(t, db.Create(account).Error)
	cfg := &model.CspIdpConfig{Name: "saml", CspAccountID: account.ID, AuthMethod: model.AuthMethodSAML, IsActive: true,
		Config: map[string]string{"role_arn": testMgmtRoleArn, "saml_provider_arn": testSamlProvider}}
	require.NoError(t, db.Create(cfg).Error)
	return NewKeycloakSamlSetupService(db), db, cfg
}

func pairRows(t *testing.T, db *gorm.DB) []model.CspSamlRolePair {
	t.Helper()
	var rows []model.CspSamlRolePair
	require.NoError(t, db.Order("id").Find(&rows).Error)
	return rows
}

func TestKeycloakSamlSetup_FirstRunAndRerun(t *testing.T) {
	k := newStatefulKeycloak(t)
	s, db, cfg := newSamlSetupService(t)
	req := &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID}

	res, err := s.Setup(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, model.SamlSetupCompleted, res.Result)
	assert.Equal(t, "off", res.AdminEventDetails)
	assert.Empty(t, res.Warnings)
	for _, item := range res.Items {
		assert.Equal(t, model.SamlSetupItemCreated, item.Result, item.Name)
	}
	require.Len(t, res.Items, 6)
	assert.Equal(t, "GET /events/config", k.calls[0], "클라이언트를 만들기 전에 이벤트 설정을 읽는다")
	assert.Equal(t, map[string][]string{k.uuid(defaultManagementSamlClient): {testMgmtPair}}, k.assigned["sa-"+k.uuid(SamlExchangeClientManagement)])
	assert.Empty(t, k.assigned["sa-"+k.uuid(SamlExchangeClientIssue)], "사용자용 서비스 계정에는 관리용 쌍이 없다")
	for _, id := range []string{SamlExchangeClientManagement, SamlExchangeClientIssue} {
		c := k.clients[k.uuid(id)]
		assert.Equal(t, false, c["fullScopeAllowed"])
		assert.Equal(t, false, c["directAccessGrantsEnabled"])
		assert.LessOrEqual(t, len("service-account-"+id), 64)
	}
	rows := pairRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, model.SamlPairApplied, rows[0].Status)
	assert.True(t, rows[0].RoleCreatedByIam && rows[0].AssignedByIam)
	stored, err := s.configs.cspIdpConfigRepo.GetByID(cfg.ID)
	require.NoError(t, err)
	assert.Equal(t, cfg.Config, stored.Config, "Config 는 바꾸지 않는다")
	body, _ := json.Marshal(res)
	assert.NotContains(t, string(body), testKcSecretMarker)

	before, writes := k.snapshot(), k.writes
	res, err = s.Setup(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, model.SamlSetupCompleted, res.Result)
	for _, item := range res.Items {
		assert.Equal(t, model.SamlSetupItemUnchanged, item.Result, item.Name)
	}
	assert.Equal(t, before, k.snapshot())
	assert.Equal(t, writes+1, k.writes, "재실행의 쓰기는 이미 있는 role 확인(409) 한 번")
	rows = pairRows(t, db)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].RoleCreatedByIam && rows[0].AssignedByIam, "IAM 이 만든 기록을 유지한다")
}

// 쓰기를 하나씩 실패시키고(반영 전 실패·반영 후 응답 실패) 다시 실행하면, 한 번에 성공한 것과 같아야 한다
func TestKeycloakSamlSetup_ResumesAfterEachFailedWrite(t *testing.T) {
	k := newStatefulKeycloak(t)
	s, _, cfg := newSamlSetupService(t)
	_, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID})
	require.NoError(t, err)
	want, total := k.snapshot(), k.writes

	for _, applied := range []bool{false, true} {
		for n := 1; n <= total; n++ {
			t.Run(fmt.Sprintf("write%d/applied=%t", n, applied), func(t *testing.T) {
				k := newStatefulKeycloak(t)
				k.failAt, k.applied = n, applied
				s, db, cfg := newSamlSetupService(t)
				req := &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID}
				res, err := s.Setup(context.Background(), req)
				require.Error(t, err)
				require.NotNil(t, res)
				assert.Equal(t, model.SamlSetupFailed, res.Result)
				assert.Contains(t, res.Error, "HTTP 500")
				assert.NotContains(t, res.Error, testKcSecretMarker)
				for _, row := range pairRows(t, db) {
					assert.Equal(t, model.SamlPairFailed, row.Status)
					assert.NotEmpty(t, row.LastError)
					assert.NotContains(t, row.LastError, testKcSecretMarker)
				}

				res, err = s.Setup(context.Background(), req)
				require.NoError(t, err)
				assert.Equal(t, model.SamlSetupCompleted, res.Result)
				assert.Equal(t, want, k.snapshot())
				rows := pairRows(t, db)
				require.Len(t, rows, 1)
				assert.Equal(t, model.SamlPairApplied, rows[0].Status)
				assert.Empty(t, rows[0].LastError)
			})
		}
	}
}

func TestKeycloakSamlSetup_AdminEventWarning(t *testing.T) {
	for _, tc := range []struct{ name, events, want, warning string }{
		{"켜짐", `{"adminEventsDetailsEnabled":true}`, "on", "details"},
		{"조회 실패", "", "unknown", "확인하지 못함"},
		{"값 없음", `{}`, "unknown", "확인하지 못함"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newStatefulKeycloak(t)
			k.events = tc.events
			s, _, _ := newSamlSetupService(t)
			res, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{})
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.AdminEventDetails)
			require.Len(t, res.Warnings, 1)
			assert.Contains(t, res.Warnings[0], tc.warning)
			assert.Nil(t, res.ManagementPair)
			for _, call := range k.calls {
				assert.NotEqual(t, "PUT /events/config", call)
			}
		})
	}
}

// 이미 있는 설정이 다르면 바꾸지 않고 알려준다. 관리용 쪽이 다르면 쌍도 등록하지 않는다
func TestKeycloakSamlSetup_ExistingDifferencesAreOnlyReported(t *testing.T) {
	setPolicy := func(samlID string, clients ...string) func(*statefulKeycloak) {
		return func(k *statefulKeycloak) {
			var ids []interface{}
			for _, c := range clients {
				ids = append(ids, k.uuid(c))
			}
			k.policies["custom"] = map[string]interface{}{"id": "custom", "name": "custom", "type": "client", "logic": "POSITIVE", "clients": ids}
			k.attached["perm-"+k.uuid(samlID)] = []string{"custom"}
		}
	}
	set := func(clientID, key string, v interface{}) func(*statefulKeycloak) {
		return func(k *statefulKeycloak) { k.clients[k.uuid(clientID)][key] = v }
	}
	for _, tc := range []struct {
		name, want string
		change     func(*statefulKeycloak)
		pairOK     bool
	}{
		{"관리용 교환 클라이언트 fullScope", "fullScopeAllowed is true", set(SamlExchangeClientManagement, "fullScopeAllowed", true), false},
		{"관리용 교환 클라이언트 direct grant", "directAccessGrantsEnabled is true", set(SamlExchangeClientManagement, "directAccessGrantsEnabled", true), false},
		{"관리용 SAML 클라이언트 role_list", `"role_list"`, set(defaultManagementSamlClient, "defaultClientScopes", []interface{}{"role_list"}), false},
		{"관리용 policy 가 더 넓음", "does not allow exactly", setPolicy(defaultManagementSamlClient, SamlExchangeClientManagement, SamlExchangeClientIssue), false},
		{"사용자용 policy 가 다른 클라이언트", "does not allow " + SamlExchangeClientIssue, setPolicy(awsSamlClientIDExample, "realm-management"), true},
		{"사용자용 하드코드 mapper", "saml-hardcode-attribute-mapper", set(awsSamlClientIDExample, "protocolMappers", []interface{}{
			map[string]interface{}{"name": "hard", "protocolMapper": "saml-hardcode-attribute-mapper", "config": map[string]interface{}{"attribute.name": samlRoleAttribute}}}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newStatefulKeycloak(t)
			s, db, cfg := newSamlSetupService(t)
			_, err := s.Setup(context.Background(), nil)
			require.NoError(t, err)
			tc.change(k)
			before := k.snapshot()
			res, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID})
			require.NoError(t, err)
			assert.Equal(t, model.SamlSetupNeedsAttention, res.Result)
			var diffs []string
			for _, item := range res.Items {
				diffs = append(diffs, item.Differences...)
			}
			assert.Contains(t, strings.Join(diffs, "\n"), tc.want)
			rows := pairRows(t, db)
			require.Len(t, rows, 1)
			if tc.pairOK {
				assert.Equal(t, model.SamlPairApplied, rows[0].Status)
				return
			}
			assert.Equal(t, model.SamlPairFailed, rows[0].Status)
			assert.Equal(t, before, k.snapshot())
		})
	}
}

func TestKeycloakSamlSetup_PairRules(t *testing.T) {
	run := func(t *testing.T, prepare func(*statefulKeycloak, *model.CspIdpConfig)) (*model.KeycloakSamlSetupResult, *statefulKeycloak, model.CspSamlRolePair) {
		k := newStatefulKeycloak(t)
		s, db, cfg := newSamlSetupService(t)
		_, err := s.Setup(context.Background(), nil)
		require.NoError(t, err)
		prepare(k, cfg)
		require.NoError(t, db.Save(cfg).Error)
		res, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID})
		require.NoError(t, err)
		rows := pairRows(t, db)
		require.Len(t, rows, 1)
		return res, k, rows[0]
	}
	providerLen := func(n int) string {
		prefix := "arn:aws:iam::000000000000:saml-provider/"
		return prefix + strings.Repeat("p", n-len(prefix)-len(testMgmtRoleArn)-1)
	}
	mgmtSA := func(k *statefulKeycloak) (string, string) {
		return "sa-" + k.uuid(SamlExchangeClientManagement), k.uuid(defaultManagementSamlClient)
	}

	for _, tc := range []struct {
		name, provider, want string
	}{
		{"255자", providerLen(255), ""},
		{"256자", providerLen(256), "256 characters"},
		{"다른 계정", "arn:aws:iam::111111111111:saml-provider/kc", "different AWS accounts"},
		{"쉼표", "arn:aws:iam::000000000000:saml-provider/k,c", "SAML provider ARN is invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, k, row := run(t, func(_ *statefulKeycloak, cfg *model.CspIdpConfig) { cfg.Config["saml_provider_arn"] = tc.provider })
			if tc.want == "" {
				assert.Equal(t, model.SamlPairApplied, row.Status)
				return
			}
			assert.Equal(t, model.SamlPairFailed, row.Status)
			assert.Contains(t, row.LastError, tc.want)
			assert.Equal(t, model.SamlSetupNeedsAttention, res.Result)
			assert.NotEmpty(t, res.Warnings)
			assert.Empty(t, k.roles, "Keycloak 에 role 을 만들지 않는다")
		})
	}

	for _, n := range []int{99, 100} {
		t.Run(fmt.Sprintf("이미 %d개", n), func(t *testing.T) {
			_, _, row := run(t, func(k *statefulKeycloak, _ *model.CspIdpConfig) {
				user, client := mgmtSA(k)
				for i := 0; i < n; i++ {
					k.assign(user, client, fmt.Sprintf("pair-%d", i))
				}
			})
			if n < 100 {
				assert.Equal(t, model.SamlPairApplied, row.Status)
				return
			}
			assert.Equal(t, model.SamlPairFailed, row.Status)
			assert.Contains(t, row.LastError, "limit 100")
		})
	}

	t.Run("관리자가 만들고 할당한 쌍은 IAM 이 만든 것으로 기록하지 않는다", func(t *testing.T) {
		_, _, row := run(t, func(k *statefulKeycloak, _ *model.CspIdpConfig) {
			user, client := mgmtSA(k)
			k.roles[client] = []kcRoleRep{{ID: "admin-role", Name: testMgmtPair}}
			k.assign(user, client, testMgmtPair)
		})
		assert.Equal(t, model.SamlPairApplied, row.Status)
		assert.False(t, row.RoleCreatedByIam || row.AssignedByIam)
	})

	t.Run("사용자용 서비스 계정이 관리용 role 을 가지면 등록하지 않는다", func(t *testing.T) {
		_, k, row := run(t, func(k *statefulKeycloak, _ *model.CspIdpConfig) {
			k.assign("sa-"+k.uuid(SamlExchangeClientIssue), k.uuid(defaultManagementSamlClient), "any")
		})
		assert.Equal(t, model.SamlPairFailed, row.Status)
		assert.Contains(t, row.LastError, SamlExchangeClientIssue)
		assert.Empty(t, k.roles)
	})
}

// IAM 이 만든 role 을 관리자가 지우고 다시 만들면 IAM 이 만든 것으로 보지 않는다. 이전 쌍은 지우지 않고 알려준다
func TestKeycloakSamlSetup_RecreatedRoleAndOldPair(t *testing.T) {
	k := newStatefulKeycloak(t)
	s, db, cfg := newSamlSetupService(t)
	req := &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID}
	_, err := s.Setup(context.Background(), req)
	require.NoError(t, err)

	client := k.uuid(defaultManagementSamlClient)
	k.roles[client][0].ID = "recreated"
	_, err = s.Setup(context.Background(), req)
	require.NoError(t, err)
	row := pairRows(t, db)[0]
	assert.Equal(t, "recreated", row.KeycloakRoleID)
	assert.False(t, row.RoleCreatedByIam || row.AssignedByIam)

	cfg.Config["role_arn"] = testMgmtRoleArn + "2"
	require.NoError(t, db.Save(cfg).Error)
	res, err := s.Setup(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, model.SamlSetupNeedsAttention, res.Result)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "earlier management pair")
	assert.Len(t, k.roles[client], 2)
	assert.Len(t, pairRows(t, db), 2)
}

// 등록한 쌍이 남아 있을 수 있을 때만, 자동으로 지우지 않으니 확인하라고 알린다
func TestKeycloakSamlSetup_WarnsAboutRemainingPair(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("전에 등록=%t", registered), func(t *testing.T) {
			k := newStatefulKeycloak(t)
			s, db, cfg := newSamlSetupService(t)
			first := &model.SetupKeycloakSamlRequest{}
			if registered {
				first.CspIdpConfigID = &cfg.ID
			}
			_, err := s.Setup(context.Background(), first)
			require.NoError(t, err)
			k.clients[k.uuid(SamlExchangeClientManagement)]["fullScopeAllowed"] = true
			before := k.snapshot()

			res, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID})
			require.NoError(t, err)
			assert.Equal(t, model.SamlPairFailed, res.ManagementPair.Status)
			assert.Equal(t, before, k.snapshot(), "남아 있는 쌍을 지우지 않는다")
			assert.Equal(t, registered, strings.Contains(strings.Join(res.Warnings, "\n"), "may still exist in Keycloak"), "%v", res.Warnings)
			require.Len(t, pairRows(t, db), 1)
		})
	}
}

func TestKeycloakSamlSetup_RequestErrorsDoNotCallKeycloak(t *testing.T) {
	k := newStatefulKeycloak(t)
	s, db, cfg := newSamlSetupService(t)
	missing := uint(999)
	_, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &missing})
	assert.ErrorIs(t, err, ErrIdpConfigNotFound)

	cases := []struct {
		name   string
		method model.AuthMethodType
		values map[string]string
	}{
		{"OIDC Config", model.AuthMethodOIDC, samlConfigValues()},
		{"role_arn 없음", model.AuthMethodSAML, map[string]string{"saml_provider_arn": testSamlProvider}},
		{"관리용 = 기본 사용자용", model.AuthMethodSAML, samlConfigValues(configKeyManagementSamlClient, awsSamlClientIDExample)},
	}
	for _, tc := range cases {
		cfg.AuthMethod, cfg.Config = tc.method, tc.values
		require.NoError(t, db.Save(cfg).Error)
		res, err := s.Setup(context.Background(), &model.SetupKeycloakSamlRequest{CspIdpConfigID: &cfg.ID})
		assert.Nil(t, res, tc.name)
		assert.True(t, IsIdpConfigRequestError(err), tc.name)
	}
	assert.Empty(t, k.calls)
	assert.Empty(t, pairRows(t, db))
}

// 사용자용 교환 policy 판정과 안내 (IAM-TECH-058 3단계, 설계 문서 12·14절). 설정 API 는 policy 를 바꾸지 않는다
func TestKeycloakSamlSetup_IssuePolicyJudgement(t *testing.T) {
	const legacy = "mciam-oidc-Client"
	type tcase struct {
		name     string
		change   func(k *statefulKeycloak)
		normal   bool
		wantCase string
		diff     string
		add      []string
	}
	policy := func(id string, clients ...string) func(k *statefulKeycloak) map[string]interface{} {
		return func(k *statefulKeycloak) map[string]interface{} {
			var ids []interface{}
			for _, c := range clients {
				ids = append(ids, k.uuid(c))
			}
			p := map[string]interface{}{"id": id, "name": id, "type": "client", "logic": "POSITIVE", "description": "admin", "clients": ids}
			k.policies[id] = p
			return p
		}
	}
	attach := func(samlID string, ids ...string) func(k *statefulKeycloak) {
		return func(k *statefulKeycloak) { k.attached["perm-"+k.uuid(samlID)] = ids }
	}
	other := "other-saml"
	for _, tc := range []tcase{
		{name: "설정 API 가 만든 policy(사용자용 교환 하나)", change: func(*statefulKeycloak) {}, normal: true},
		{name: "사용자용 교환 + 기존 OIDC 클라이언트", change: func(k *statefulKeycloak) {
			policy("both", SamlExchangeClientIssue, legacy)(k)
			attach(awsSamlClientIDExample, "both")(k)
		}, normal: true},
		{name: "A: 기존 policy 를 사용자용만 씀", change: func(k *statefulKeycloak) {
			policy("legacy-exchange", legacy)(k)
			attach(awsSamlClientIDExample, "legacy-exchange")(k)
		}, wantCase: policyCaseAdd, diff: "does not allow " + SamlExchangeClientIssue, add: []string{SamlExchangeClientIssue}},
		{name: "B: 다른 permission 도 같은 policy 를 씀", change: func(k *statefulKeycloak) {
			policy("legacy-exchange", legacy)(k)
			attach(awsSamlClientIDExample, "legacy-exchange")(k)
			attach(other, "legacy-exchange")(k)
		}, wantCase: policyCaseSplit, diff: "also used by 1 other permissions", add: []string{SamlExchangeClientIssue, legacy}},
		{name: "B: 사용자용 교환을 허용해도 공유하면 정상이 아님", change: func(k *statefulKeycloak) {
			policy("shared", SamlExchangeClientIssue, legacy)(k)
			attach(awsSamlClientIDExample, "shared")(k)
			attach(other, "shared")(k)
		}, wantCase: policyCaseSplit, diff: "would allow the exchange to them too", add: []string{SamlExchangeClientIssue, legacy}},
		{name: "B: 공유 policy 이름이 설정 API 의 이름이면 다른 이름을 권함", change: func(k *statefulKeycloak) {
			id := "mciam-saml-exchange-" + SamlExchangeClientIssue
			policy(id, SamlExchangeClientIssue)(k)
			attach(awsSamlClientIDExample, id)(k)
			attach(other, id)(k)
		}, wantCase: policyCaseSplit, diff: "also used by", add: []string{SamlExchangeClientIssue}},
		{name: "policy 가 2개", change: func(k *statefulKeycloak) {
			policy("legacy-exchange", legacy)(k)
			attach(awsSamlClientIDExample, "legacy-exchange", k.attached["perm-"+k.uuid(awsSamlClientIDExample)][0])(k)
		}, wantCase: policyCaseManual, diff: "2 exchange policies are attached"},
		{name: "알 수 없는 클라이언트도 허용", change: func(k *statefulKeycloak) {
			policy("wide", SamlExchangeClientIssue, "realm-management")(k)
			attach(awsSamlClientIDExample, "wide")(k)
		}, wantCase: policyCaseManual, diff: "also allows realm-management"},
		{name: "NEGATIVE", change: func(k *statefulKeycloak) {
			p := policy("neg", SamlExchangeClientIssue)(k)
			p["logic"] = "NEGATIVE"
			attach(awsSamlClientIDExample, "neg")(k)
		}, wantCase: policyCaseManual, diff: "logic NEGATIVE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newStatefulKeycloak(t)
			config.KC.OIDCClientName = legacy
			k.clients["legacy"] = map[string]interface{}{"id": "legacy", "clientId": legacy}
			k.clients["other"] = map[string]interface{}{"id": "other", "clientId": other}
			s, _, _ := newSamlSetupService(t)
			_, err := s.Setup(context.Background(), nil)
			require.NoError(t, err)
			tc.change(k)
			before := k.snapshot()
			res, err := s.Setup(context.Background(), nil)
			require.NoError(t, err)
			assert.Equal(t, before, k.snapshot(), "policy 를 바꾸지 않는다")
			var item *model.KeycloakSamlSetupItem
			for _, it := range res.Items {
				if it.Kind == "exchange_policy" && it.Purpose == model.SamlPairPurposeIssue {
					item = it
				}
			}
			require.NotNil(t, item)
			if tc.normal {
				assert.Equal(t, model.SamlSetupItemUnchanged, item.Result)
				assert.Empty(t, item.Differences)
				assert.Nil(t, item.Guidance)
				return
			}
			assert.Equal(t, model.SamlSetupNeedsAttention, item.Result)
			assert.Equal(t, model.SamlSetupNeedsAttention, res.Result)
			assert.Contains(t, strings.Join(item.Differences, "\n"), tc.diff)
			require.NotNil(t, item.Guidance)
			g := item.Guidance
			assert.Equal(t, tc.wantCase, g.Case)
			assert.Equal(t, "perm-"+k.uuid(awsSamlClientIDExample), g.PermissionID)
			assert.Equal(t, tc.add, g.AddClients)
			steps := strings.Join(g.Steps, "\n")
			assert.Contains(t, steps, "POST /api/setup/keycloak-saml again")
			switch tc.wantCase {
			case policyCaseAdd:
				assert.Equal(t, "legacy-exchange", g.PolicyID)
				assert.Contains(t, steps, "full value")
				assert.Empty(t, g.SharedWith)
			case policyCaseSplit:
				assert.NotEmpty(t, g.SharedWith)
				assert.NotContains(t, g.Steps[0], fmt.Sprintf("%q,", g.PolicyName), "새 policy 이름은 지금 policy 이름과 달라야 한다")
				assert.Contains(t, steps, "in one request")
				assert.Contains(t, steps, "do not attach the new policy next to")
			}
			body, err := json.Marshal(res)
			require.NoError(t, err)
			assert.NotContains(t, string(body), testKcSecretMarker)
		})
	}
}
