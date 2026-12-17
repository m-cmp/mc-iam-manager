package handler

// aws SECRET_KEY IdP Config 는 저장하지 못한다 (생성·config 수정 400). 다른 CSP SECRET_KEY 와 aws OIDC 는 그대로

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdpConfigHandler_AwsSecretKeyBlocked(t *testing.T) {
	db := setupAuthMethodTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CspIdpConfig{}, &model.CspAccount{}))
	aws := &model.CspAccount{Name: "aws-blk", CspType: "aws", AccountInfo: map[string]string{"account_id": "111111111111"}, IsActive: true}
	ali := &model.CspAccount{Name: "ali-ok", CspType: "alibaba", AccountInfo: map[string]string{"account_id": "1"}, IsActive: true}
	require.NoError(t, db.Create(aws).Error)
	require.NoError(t, db.Create(ali).Error)
	// shared cache DB 를 다른 테스트와 함께 쓰므로 만든 행을 지운다
	t.Cleanup(func() {
		db.Where("csp_account_id IN ?", []uint{aws.ID, ali.ID}).Delete(&model.CspIdpConfig{})
		db.Delete(&model.CspAccount{}, []uint{aws.ID, ali.ID})
	})
	h := NewCspIdpConfigHandler(db)
	create := func(name string, acc uint, method, config string) (int, map[string]interface{}) {
		body := fmt.Sprintf(`{"name":%q,"csp_account_id":%d,"auth_method":%q,"config":%s}`, name, acc, method, config)
		rec := guardCall(t, http.MethodPost, "/api/csp-idp-configs", body, nil, h.CreateCspIdpConfig)
		var out map[string]interface{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
		return rec.Code, out
	}
	keys := `{"access_key_id":"AK","secret_access_key":"SK"}`

	code, out := create("aws-sk", aws.ID, "SECRET_KEY", keys)
	assert.Equal(t, http.StatusBadRequest, code, "%v", out)
	assert.Contains(t, out["error"], "aws does not use SECRET_KEY; use an OIDC or SAML IdP config for aws")

	code, out = create("ali-sk", ali.ID, "SECRET_KEY", keys)
	assert.Equal(t, http.StatusCreated, code, "다른 CSP SECRET_KEY 는 그대로: %v", out)

	code, out = create("aws-oidc", aws.ID, "OIDC", `{"role_arn":"arn:aws:iam::111111111111:role/m"}`)
	assert.Equal(t, http.StatusCreated, code, "aws OIDC 는 영향 없음: %v", out)

	// 차단 전에 저장돼 있던 aws SECRET_KEY Config 의 config 수정
	old := &model.CspIdpConfig{Name: "aws-sk-old", CspAccountID: aws.ID, AuthMethod: model.AuthMethodSecretKey, Config: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}, IsActive: true}
	require.NoError(t, db.Create(old).Error)
	id := map[string]string{"configId": fmt.Sprint(old.ID)}
	rec := guardCall(t, http.MethodPut, "/api/csp-idp-configs/id/x", `{"config":{"access_key_id":"AK2","secret_access_key":"SK2"}}`, id, h.UpdateCspIdpConfig)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "use an OIDC or SAML IdP config for aws")
	rec = guardCall(t, http.MethodPut, "/api/csp-idp-configs/id/x", `{"is_active":false}`, id, h.UpdateCspIdpConfig)
	assert.Equal(t, http.StatusOK, rec.Code, "비활성화는 된다: %s", rec.Body.String())
}
