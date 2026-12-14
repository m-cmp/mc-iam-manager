package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realmSettingsServer realm 조회에 current 를 돌려주고, 생성·수정 요청의 본문을 기록한다
func realmSettingsServer(t *testing.T, current map[string]interface{}) *[]map[string]interface{} {
	t.Helper()
	writes := &[]map[string]interface{}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(current)
			return
		}
		body := map[string]interface{}{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		*writes = append(*writes, body)
		if r.Method == http.MethodPost {
			w.Header().Set("Location", "http://"+r.Host+"/admin/realms/t")
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	old := config.KC
	config.KC = &config.KeycloakConfig{Realm: "t", Host: srv.URL, Client: gocloak.NewClient(srv.URL)}
	t.Cleanup(func() { config.KC = old; srv.Close() })
	t.Setenv("MC_IAM_MANAGER_ACCESS_TOKEN_LIFESPAN", "")
	return writes
}

func TestCreateRealm_SsoSessionIdle(t *testing.T) {
	for env, want := range map[string]float64{"": 3600, "7200": 7200} {
		writes := realmSettingsServer(t, nil)
		t.Setenv("MC_IAM_MANAGER_SSO_SESSION_IDLE_TIMEOUT", env)
		_, err := (&keycloakService{}).CreateRealm(context.Background(), "x")
		require.NoError(t, err)
		require.Len(t, *writes, 1)
		assert.EqualValues(t, 1800, (*writes)[0]["accessTokenLifespan"])
		assert.EqualValues(t, want, (*writes)[0]["ssoSessionIdleTimeout"])
		assert.NotContains(t, (*writes)[0], "ssoSessionMaxLifespan")
	}
}

func TestEnsureRealmTokenSettings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		access int
		idle   int
		env    string
		want   interface{} // 수정 요청의 ssoSessionIdleTimeout. nil 이면 수정하지 않음
	}{
		{"지정하지 않으면 관리자가 정한 값을 유지", 1800, 900, "", nil},
		{"access 수명만 바꿀 때도 Idle 은 유지", 60, 900, "", 900},
		{"지정하면 바꾼다", 1800, 1800, "3600", 3600},
		{"이미 같으면 쓰지 않는다", 1800, 3600, "3600", nil},
		{"잘못된 값이면 바꾸지 않는다", 1800, 900, "abc", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := realmSettingsServer(t, map[string]interface{}{"realm": "t", "accessTokenLifespan": tc.access, "ssoSessionIdleTimeout": tc.idle})
			t.Setenv("MC_IAM_MANAGER_SSO_SESSION_IDLE_TIMEOUT", tc.env)
			require.NoError(t, (&keycloakService{}).ensureRealmTokenSettings(context.Background(), "x"))
			if tc.want == nil {
				assert.Empty(t, *writes)
				return
			}
			require.Len(t, *writes, 1)
			assert.EqualValues(t, tc.want, (*writes)[0]["ssoSessionIdleTimeout"])
			assert.EqualValues(t, 1800, (*writes)[0]["accessTokenLifespan"])
		})
	}
}
