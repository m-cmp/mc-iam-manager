package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// fakeAwsPolicyAPI AWS 정책 연결 호출을 기록한다. 각 err 를 채우면 그 호출이 실패한다.
type fakeAwsPolicyAPI struct {
	awsRoles                                                         map[string]*fakeAwsRoleState
	listErr, deleteRoleErr                                           error
	policies                                                         map[string]*fakeAwsPolicy
	getPolicyErr, createPolicyErr, createVersionErr, deletePolicyErr error
	calls                                                            []string
	attachErr, detachErr, putErr, deleteErr                          error
	lastPutDoc, lastPutName, lastAttachArn                           string
	listPoliciesPages                                                [][]iamtypes.Policy // sync: 페이지별 정책
	listPoliciesErr, getVersionErr                                   error
}

func (f *fakeAwsPolicyAPI) GetPolicyVersion(_ context.Context, in *iam.GetPolicyVersionInput, _ ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	f.calls = append(f.calls, "getPolicyVersion:"+aws.ToString(in.PolicyArn)+":"+aws.ToString(in.VersionId))
	if f.getVersionErr != nil {
		return nil, f.getVersionErr
	}
	out := &iamtypes.PolicyVersion{VersionId: in.VersionId}
	if p := f.policyStore()[aws.ToString(in.PolicyArn)]; p != nil {
		if doc, ok := p.docs[aws.ToString(in.VersionId)]; ok {
			out.Document = aws.String(doc)
		}
	}
	return &iam.GetPolicyVersionOutput{PolicyVersion: out}, nil
}

func (f *fakeAwsPolicyAPI) ListPolicies(_ context.Context, in *iam.ListPoliciesInput, _ ...func(*iam.Options)) (*iam.ListPoliciesOutput, error) {
	f.calls = append(f.calls, "listPolicies:"+string(in.Scope)+":"+aws.ToString(in.Marker))
	if f.listPoliciesErr != nil {
		return nil, f.listPoliciesErr
	}
	page := 0
	if in.Marker != nil {
		page = 1
	}
	out := &iam.ListPoliciesOutput{}
	if page < len(f.listPoliciesPages) {
		out.Policies = f.listPoliciesPages[page]
	}
	if page == 0 && len(f.listPoliciesPages) > 1 {
		out.IsTruncated, out.Marker = true, aws.String("next")
	}
	return out, nil
}

func (f *fakeAwsPolicyAPI) AttachRolePolicy(_ context.Context, in *iam.AttachRolePolicyInput, _ ...func(*iam.Options)) (*iam.AttachRolePolicyOutput, error) {
	f.calls = append(f.calls, "attach:"+aws.ToString(in.RoleName)+":"+aws.ToString(in.PolicyArn))
	f.lastAttachArn = aws.ToString(in.PolicyArn)
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	if r := f.role(aws.ToString(in.RoleName)); r != nil {
		if _, had := removeString(r.attached, aws.ToString(in.PolicyArn)); !had {
			r.attached = append(r.attached, aws.ToString(in.PolicyArn))
		}
	}
	return &iam.AttachRolePolicyOutput{}, nil
}

func (f *fakeAwsPolicyAPI) DetachRolePolicy(_ context.Context, in *iam.DetachRolePolicyInput, _ ...func(*iam.Options)) (*iam.DetachRolePolicyOutput, error) {
	f.calls = append(f.calls, "detach:"+aws.ToString(in.RoleName)+":"+aws.ToString(in.PolicyArn))
	if f.detachErr != nil {
		return nil, f.detachErr
	}
	if r := f.role(aws.ToString(in.RoleName)); r != nil {
		var had bool
		if r.attached, had = removeString(r.attached, aws.ToString(in.PolicyArn)); !had {
			return nil, noSuchEntity
		}
	}
	return &iam.DetachRolePolicyOutput{}, nil
}

func (f *fakeAwsPolicyAPI) PutRolePolicy(_ context.Context, in *iam.PutRolePolicyInput, _ ...func(*iam.Options)) (*iam.PutRolePolicyOutput, error) {
	f.calls = append(f.calls, "put:"+aws.ToString(in.RoleName)+":"+aws.ToString(in.PolicyName))
	f.lastPutDoc, f.lastPutName = aws.ToString(in.PolicyDocument), aws.ToString(in.PolicyName)
	if f.putErr != nil {
		return nil, f.putErr
	}
	if r := f.role(aws.ToString(in.RoleName)); r != nil {
		if _, had := removeString(r.inline, aws.ToString(in.PolicyName)); !had {
			r.inline = append(r.inline, aws.ToString(in.PolicyName))
		}
	}
	return &iam.PutRolePolicyOutput{}, nil
}

func (f *fakeAwsPolicyAPI) DeleteRolePolicy(_ context.Context, in *iam.DeleteRolePolicyInput, _ ...func(*iam.Options)) (*iam.DeleteRolePolicyOutput, error) {
	f.calls = append(f.calls, "delete:"+aws.ToString(in.RoleName)+":"+aws.ToString(in.PolicyName))
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	if r := f.role(aws.ToString(in.RoleName)); r != nil {
		var had bool
		if r.inline, had = removeString(r.inline, aws.ToString(in.PolicyName)); !had {
			return nil, noSuchEntity
		}
	}
	return &iam.DeleteRolePolicyOutput{}, nil
}

// fakeAwsPolicy 고객 관리형 정책 (버전 포함)
type fakeAwsPolicy struct {
	name, arn   string
	attachments int32
	versions    []iamtypes.PolicyVersion // CreateDate 오름차순
	docs        map[string]string
	nextVersion int
}

func (f *fakeAwsPolicyAPI) policyStore() map[string]*fakeAwsPolicy {
	if f.policies == nil {
		f.policies = map[string]*fakeAwsPolicy{}
	}
	return f.policies
}

func (f *fakeAwsPolicyAPI) addPolicy(name, arn, doc string, versions int) *fakeAwsPolicy {
	p := &fakeAwsPolicy{name: name, arn: arn, docs: map[string]string{}}
	for i := 0; i < versions; i++ {
		p.addVersion(doc, i == versions-1)
	}
	f.policyStore()[arn] = p
	return p
}

func (p *fakeAwsPolicy) addVersion(doc string, setDefault bool) {
	p.nextVersion++
	id := fmt.Sprintf("v%d", p.nextVersion)
	if setDefault {
		for i := range p.versions {
			p.versions[i].IsDefaultVersion = false
		}
	}
	created := time.Date(2026, 1, 1, 0, p.nextVersion, 0, 0, time.UTC)
	p.versions = append(p.versions, iamtypes.PolicyVersion{VersionId: aws.String(id), IsDefaultVersion: setDefault, CreateDate: &created})
	p.docs[id] = doc
}

func (p *fakeAwsPolicy) defaultDoc() string {
	for _, v := range p.versions {
		if v.IsDefaultVersion {
			return p.docs[aws.ToString(v.VersionId)]
		}
	}
	return ""
}

func (f *fakeAwsPolicyAPI) GetPolicy(_ context.Context, in *iam.GetPolicyInput, _ ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	f.calls = append(f.calls, "getPolicy:"+aws.ToString(in.PolicyArn))
	if f.getPolicyErr != nil {
		return nil, f.getPolicyErr
	}
	p := f.policyStore()[aws.ToString(in.PolicyArn)]
	if p == nil {
		return nil, noSuchEntity
	}
	out := &iamtypes.Policy{Arn: aws.String(p.arn), PolicyName: aws.String(p.name), AttachmentCount: aws.Int32(p.attachments)}
	for _, v := range p.versions {
		if v.IsDefaultVersion {
			out.DefaultVersionId = v.VersionId
		}
	}
	return &iam.GetPolicyOutput{Policy: out}, nil
}

func (f *fakeAwsPolicyAPI) CreatePolicy(_ context.Context, in *iam.CreatePolicyInput, _ ...func(*iam.Options)) (*iam.CreatePolicyOutput, error) {
	f.calls = append(f.calls, "createPolicy:"+aws.ToString(in.PolicyName))
	if f.createPolicyErr != nil {
		return nil, f.createPolicyErr
	}
	arn := "arn:aws:iam::111111111111:policy/" + aws.ToString(in.PolicyName)
	p := f.addPolicy(aws.ToString(in.PolicyName), arn, aws.ToString(in.PolicyDocument), 1)
	return &iam.CreatePolicyOutput{Policy: &iamtypes.Policy{Arn: aws.String(p.arn), PolicyName: aws.String(p.name)}}, nil
}

func (f *fakeAwsPolicyAPI) CreatePolicyVersion(_ context.Context, in *iam.CreatePolicyVersionInput, _ ...func(*iam.Options)) (*iam.CreatePolicyVersionOutput, error) {
	f.calls = append(f.calls, "createPolicyVersion:"+aws.ToString(in.PolicyArn))
	if f.createVersionErr != nil {
		return nil, f.createVersionErr
	}
	p := f.policyStore()[aws.ToString(in.PolicyArn)]
	if p == nil {
		return nil, noSuchEntity
	}
	if len(p.versions) >= 5 {
		return nil, &iamtypes.LimitExceededException{Message: aws.String("version limit")}
	}
	p.addVersion(aws.ToString(in.PolicyDocument), in.SetAsDefault)
	return &iam.CreatePolicyVersionOutput{}, nil
}

func (f *fakeAwsPolicyAPI) ListPolicyVersions(_ context.Context, in *iam.ListPolicyVersionsInput, _ ...func(*iam.Options)) (*iam.ListPolicyVersionsOutput, error) {
	f.calls = append(f.calls, "listPolicyVersions:"+aws.ToString(in.PolicyArn))
	p := f.policyStore()[aws.ToString(in.PolicyArn)]
	if p == nil {
		return nil, noSuchEntity
	}
	// AWS 는 최신 순으로 돌려준다
	out := make([]iamtypes.PolicyVersion, len(p.versions))
	for i := range p.versions {
		out[len(p.versions)-1-i] = p.versions[i]
	}
	return &iam.ListPolicyVersionsOutput{Versions: out}, nil
}

func (f *fakeAwsPolicyAPI) DeletePolicyVersion(_ context.Context, in *iam.DeletePolicyVersionInput, _ ...func(*iam.Options)) (*iam.DeletePolicyVersionOutput, error) {
	f.calls = append(f.calls, "deletePolicyVersion:"+aws.ToString(in.VersionId))
	p := f.policyStore()[aws.ToString(in.PolicyArn)]
	if p == nil {
		return nil, noSuchEntity
	}
	for i, v := range p.versions {
		if aws.ToString(v.VersionId) == aws.ToString(in.VersionId) {
			if v.IsDefaultVersion {
				return nil, &iamtypes.DeleteConflictException{Message: aws.String("default version")}
			}
			p.versions = append(p.versions[:i], p.versions[i+1:]...)
			return &iam.DeletePolicyVersionOutput{}, nil
		}
	}
	return nil, noSuchEntity
}

func (f *fakeAwsPolicyAPI) DeletePolicy(_ context.Context, in *iam.DeletePolicyInput, _ ...func(*iam.Options)) (*iam.DeletePolicyOutput, error) {
	f.calls = append(f.calls, "deletePolicy:"+aws.ToString(in.PolicyArn))
	if f.deletePolicyErr != nil {
		return nil, f.deletePolicyErr
	}
	p := f.policyStore()[aws.ToString(in.PolicyArn)]
	if p == nil {
		return nil, noSuchEntity
	}
	if len(p.versions) > 1 {
		return nil, &iamtypes.DeleteConflictException{Message: aws.String("delete non-default versions first")}
	}
	delete(f.policies, p.arn)
	return &iam.DeletePolicyOutput{}, nil
}

// fakeAwsRoleState CspRole 삭제 테스트용 AWS Role 상태
type fakeAwsRoleState struct {
	attached []string // managed·custom 정책 ARN
	inline   []string
	profiles []string
}

func (f *fakeAwsPolicyAPI) role(name string) *fakeAwsRoleState {
	if f.awsRoles == nil {
		return nil
	}
	return f.awsRoles[name]
}

func (f *fakeAwsPolicyAPI) addRole(name string, attached, inline, profiles []string) *fakeAwsRoleState {
	if f.awsRoles == nil {
		f.awsRoles = map[string]*fakeAwsRoleState{}
	}
	r := &fakeAwsRoleState{attached: attached, inline: inline, profiles: profiles}
	f.awsRoles[name] = r
	return r
}

func removeString(list []string, v string) ([]string, bool) {
	for i, x := range list {
		if x == v {
			return append(list[:i:i], list[i+1:]...), true
		}
	}
	return list, false
}

// page 1개씩 돌려줘 페이지네이션을 확인한다
func pageOf(list []string, marker *string) ([]string, *string) {
	start := 0
	if marker != nil {
		fmt.Sscanf(*marker, "%d", &start)
	}
	if start >= len(list) {
		return nil, nil
	}
	if start+1 < len(list) {
		next := fmt.Sprintf("%d", start+1)
		return list[start : start+1], &next
	}
	return list[start:], nil
}

func (f *fakeAwsPolicyAPI) ListAttachedRolePolicies(_ context.Context, in *iam.ListAttachedRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	f.calls = append(f.calls, "listAttached:"+aws.ToString(in.RoleName))
	if f.listErr != nil {
		return nil, f.listErr
	}
	r := f.role(aws.ToString(in.RoleName))
	if r == nil {
		return nil, noSuchEntity
	}
	items, next := pageOf(r.attached, in.Marker)
	out := &iam.ListAttachedRolePoliciesOutput{IsTruncated: next != nil, Marker: next}
	for _, a := range items {
		out.AttachedPolicies = append(out.AttachedPolicies, iamtypes.AttachedPolicy{PolicyArn: aws.String(a), PolicyName: aws.String(roleNameFromArn(a))})
	}
	return out, nil
}

func (f *fakeAwsPolicyAPI) ListRolePolicies(_ context.Context, in *iam.ListRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	f.calls = append(f.calls, "listInline:"+aws.ToString(in.RoleName))
	if f.listErr != nil {
		return nil, f.listErr
	}
	r := f.role(aws.ToString(in.RoleName))
	if r == nil {
		return nil, noSuchEntity
	}
	items, next := pageOf(r.inline, in.Marker)
	return &iam.ListRolePoliciesOutput{PolicyNames: items, IsTruncated: next != nil, Marker: next}, nil
}

func (f *fakeAwsPolicyAPI) ListInstanceProfilesForRole(_ context.Context, in *iam.ListInstanceProfilesForRoleInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesForRoleOutput, error) {
	f.calls = append(f.calls, "listProfiles:"+aws.ToString(in.RoleName))
	if f.listErr != nil {
		return nil, f.listErr
	}
	r := f.role(aws.ToString(in.RoleName))
	if r == nil {
		return nil, noSuchEntity
	}
	items, next := pageOf(r.profiles, in.Marker)
	out := &iam.ListInstanceProfilesForRoleOutput{IsTruncated: next != nil, Marker: next}
	for _, p := range items {
		out.InstanceProfiles = append(out.InstanceProfiles, iamtypes.InstanceProfile{InstanceProfileName: aws.String(p)})
	}
	return out, nil
}

func (f *fakeAwsPolicyAPI) DeleteRole(_ context.Context, in *iam.DeleteRoleInput, _ ...func(*iam.Options)) (*iam.DeleteRoleOutput, error) {
	name := aws.ToString(in.RoleName)
	f.calls = append(f.calls, "deleteRole:"+name)
	if f.deleteRoleErr != nil {
		return nil, f.deleteRoleErr
	}
	r := f.role(name)
	if r == nil {
		return nil, noSuchEntity
	}
	if len(r.attached)+len(r.inline)+len(r.profiles) > 0 {
		return nil, &iamtypes.DeleteConflictException{Message: aws.String("must detach all policies first")}
	}
	delete(f.awsRoles, name)
	return &iam.DeleteRoleOutput{}, nil
}

type bindingFixture struct {
	svc  *CspPolicyService
	db   *gorm.DB
	api  *fakeAwsPolicyAPI
	cfg  *model.CspIdpConfig
	role *model.CspRole
}

func newBindingFixture(t *testing.T) *bindingFixture {
	t.Helper()
	db := setupTestDB(t)
	cfg := seedIdpConfig(t, db, "aws-oidc", "aws", model.AuthMethodOIDC, true,
		map[string]string{"role_arn": testManagementRoleArn, "oidc_provider_arn": testOidcProviderArn, "audience": "mciam-oidc-Client"})
	svc := NewCspPolicyService(db, nil)
	api := &fakeAwsPolicyAPI{}
	svc.awsPolicyClient = func(*model.CspIdpConfig) (awsPolicyAPI, error) { return api, nil }
	role := seedBindingRole(t, db, "mciam-t045-p1", &cfg.ID)
	return &bindingFixture{svc: svc, db: db, api: api, cfg: cfg, role: role}
}

func seedBindingRole(t *testing.T, db *gorm.DB, name string, cfgID *uint) *model.CspRole {
	t.Helper()
	role := &model.CspRole{Name: name, CspType: "aws", Status: "created", IamIdentifier: "arn:aws:iam::111111111111:role/" + name, CspIdpConfigID: cfgID}
	require.NoError(t, db.Create(role).Error)
	return role
}

func (f *bindingFixture) policy(t *testing.T, name string, typ model.PolicyType, arn string, doc map[string]interface{}) *model.CspPolicy {
	t.Helper()
	p := &model.CspPolicy{Name: name, CspAccountID: f.cfg.CspAccountID, PolicyType: typ, PolicyArn: arn, PolicyDoc: doc}
	require.NoError(t, f.db.Create(p).Error)
	return p
}

func (f *bindingFixture) mapping(t *testing.T, roleID, policyID uint) *model.CspRolePolicyMapping {
	t.Helper()
	var m model.CspRolePolicyMapping
	err := f.db.Where("csp_role_id = ? AND csp_policy_id = ?", roleID, policyID).Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	require.NoError(t, err)
	return &m
}

func (f *bindingFixture) mappingCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, f.db.Model(&model.CspRolePolicyMapping{}).Count(&n).Error)
	return n
}

func requireBindingError(t *testing.T, err error, status int, code string) {
	t.Helper()
	be, ok := AsPolicyBindingError(err)
	require.True(t, ok, "PolicyBindingError 여야 함: %v", err)
	assert.Equal(t, status, be.Status, be.Msg)
	assert.Equal(t, code, be.Code, be.Msg)
}

const testManagedArn = "arn:aws:iam::111111111111:policy/mciam-t045-policy"

var noSuchEntity = &iamtypes.NoSuchEntityException{Message: aws.String("not found")}
var awsDenied = &smithy.GenericAPIError{Code: "AccessDenied", Message: "not authorized"}

func TestAttachPolicy_ManagedAppliedInAws(t *testing.T) {
	f := newBindingFixture(t)
	p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)

	res, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
	assert.Empty(t, res.Warnings)
	assert.Equal(t, []string{"attach:mciam-t045-p1:" + testManagedArn}, f.api.calls)
	m := f.mapping(t, f.role.ID, p.ID)
	require.NotNil(t, m)
	assert.Equal(t, model.PolicyAwsStatusApplied, m.AwsStatus)
	assert.NotNil(t, m.AppliedAt)

	// 다시 요청해도 멱등 (행 1개, AWS 재반영)
	res, err = f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
	assert.Len(t, f.api.calls, 2)
	assert.EqualValues(t, 1, f.mappingCount(t))
}

func TestAttachPolicy_InlineSendsDocumentAsIs(t *testing.T) {
	f := newBindingFixture(t)
	doc := map[string]interface{}{
		"Version": "2012-10-17",
		"Statement": []interface{}{map[string]interface{}{
			"Sid": "ReadOnlyS3", "Effect": "Allow", "Action": "s3:GetObject", "Resource": "*",
			"Condition": map[string]interface{}{"StringEquals": map[string]interface{}{"aws:RequestedRegion": "ap-northeast-2"}},
		}},
	}
	p := f.policy(t, "mciam-t045-inline", model.PolicyTypeInline, "", doc)

	res, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
	assert.Equal(t, "mciam-t045-inline", f.api.lastPutName)
	var sent map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(f.api.lastPutDoc), &sent))
	assert.Equal(t, doc, sent, "Sid·Condition·문자열 Action 이 그대로 전달돼야 한다")
}

func TestAttachPolicy_AwsFailureRecordedAndRetried(t *testing.T) {
	f := newBindingFixture(t)
	p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, "arn:aws:iam::111111111111:policy/does-not-exist", nil)
	f.api.attachErr = noSuchEntity

	res, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err, "AWS 실패는 요청 오류가 아니다")
	assert.Equal(t, model.PolicyBindingFailed, res.Result)
	assert.Equal(t, "csp_error", res.ErrorCode)
	require.Len(t, res.Warnings, 1)
	m := f.mapping(t, f.role.ID, p.ID)
	require.NotNil(t, m)
	assert.Equal(t, model.PolicyAwsStatusFailed, m.AwsStatus)
	assert.Contains(t, m.LastError, "not found")
	assert.Nil(t, m.AppliedAt)

	// 원인을 고치고 다시 요청하면 applied
	f.api.attachErr = nil
	res, err = f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
	m = f.mapping(t, f.role.ID, p.ID)
	assert.Equal(t, model.PolicyAwsStatusApplied, m.AwsStatus)
	assert.Empty(t, m.LastError)
	assert.NotNil(t, m.AppliedAt)
	assert.EqualValues(t, 1, f.mappingCount(t))
}

func TestAttachPolicy_LegacyDbOnlyMappingReapplied(t *testing.T) {
	f := newBindingFixture(t)
	p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)
	// 기존 구현이 남긴 DB 전용 행 (aws_status 빈 값)
	require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID}).Error)

	res, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
	assert.Len(t, f.api.calls, 1)
	assert.Equal(t, model.PolicyAwsStatusApplied, f.mapping(t, f.role.ID, p.ID).AwsStatus)
}

func TestDetachPolicy(t *testing.T) {
	t.Run("managed 해제 후 행 삭제", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)
		_, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
		require.NoError(t, err)

		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
		assert.Equal(t, "detach:mciam-t045-p1:"+testManagedArn, f.api.calls[1])
		assert.Nil(t, f.mapping(t, f.role.ID, p.ID))
	})
	t.Run("inline 은 DeleteRolePolicy", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-inline", model.PolicyTypeInline, "", map[string]interface{}{"Version": "2012-10-17", "Statement": []interface{}{}})
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID, AwsStatus: model.PolicyAwsStatusApplied}).Error)
		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
		assert.Equal(t, []string{"delete:mciam-t045-p1:mciam-t045-inline"}, f.api.calls)
	})
	t.Run("AWS NoSuchEntity 는 성공 (DB 전용 행 정리)", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID}).Error)
		f.api.detachErr = noSuchEntity
		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
		assert.Nil(t, f.mapping(t, f.role.ID, p.ID))
	})
	t.Run("AWS 실패는 detach_failed 로 남기고 재요청으로 해제", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)
		_, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
		require.NoError(t, err)
		f.api.detachErr = awsDenied

		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetachFailed, res.Result)
		require.Len(t, res.Warnings, 1)
		m := f.mapping(t, f.role.ID, p.ID)
		require.NotNil(t, m)
		assert.Equal(t, model.PolicyAwsStatusDetachFailed, m.AwsStatus)
		assert.Contains(t, m.LastError, "AccessDenied")
		assert.NotNil(t, m.AppliedAt, "applied_at 은 유지")

		f.api.detachErr = nil
		res, err = f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
		assert.Nil(t, f.mapping(t, f.role.ID, p.ID))
	})
	t.Run("매핑이 없으면 404, AWS 호출 없음", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-policy", model.PolicyTypeManaged, testManagedArn, nil)
		_, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		requireBindingError(t, err, http.StatusNotFound, "not_found")
		assert.Empty(t, f.api.calls)
	})
	t.Run("custom 은 AWS 호출 없이 행만 삭제", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-custom", model.PolicyTypeCustom, "", nil)
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID}).Error)
		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
		assert.Empty(t, f.api.calls)
		assert.Nil(t, f.mapping(t, f.role.ID, p.ID))
	})
	t.Run("거부 목록 정책도 해제는 허용", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "AdministratorAccess", model.PolicyTypeManaged, "arn:aws:iam::aws:policy/AdministratorAccess", nil)
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID}).Error)
		res, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PolicyBindingDetached, res.Result)
	})
}

// 요청 오류는 기록 없이 거절한다 (AWS 호출 0, 매핑 행 0)
func TestPolicyBinding_RejectedRequestsWriteNothing(t *testing.T) {
	adminDoc := func(action interface{}) map[string]interface{} {
		return map[string]interface{}{"Version": "2012-10-17", "Statement": []interface{}{map[string]interface{}{"Effect": "Allow", "Action": action, "Resource": "*"}}}
	}
	cases := []struct {
		name   string
		setup  func(t *testing.T, f *bindingFixture) (roleID, policyID uint)
		status int
		code   string
	}{
		{"Role 없음", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return 9999, f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil).ID
		}, http.StatusNotFound, "not_found"},
		{"정책 없음", func(t *testing.T, f *bindingFixture) (uint, uint) { return f.role.ID, 9999 }, http.StatusNotFound, "not_found"},
		{"관리용 Role", func(t *testing.T, f *bindingFixture) (uint, uint) {
			r := seedBindingRole(t, f.db, "mciam-platformadmin", &f.cfg.ID)
			return r.ID, f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil).ID
		}, http.StatusConflict, "protected"},
		{"mciam-* 가 아닌 Role", func(t *testing.T, f *bindingFixture) (uint, uint) {
			r := seedBindingRole(t, f.db, "shared-role", &f.cfg.ID)
			return r.ID, f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"aws 가 아닌 Role", func(t *testing.T, f *bindingFixture) (uint, uint) {
			r := &model.CspRole{Name: "mciam-t045-gcp", CspType: "gcp", Status: "created"}
			require.NoError(t, f.db.Create(r).Error)
			return r.ID, f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil).ID
		}, http.StatusBadRequest, "invalid_request"},
		{"AdministratorAccess", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "AdministratorAccess", model.PolicyTypeManaged, "arn:aws:iam::aws:policy/AdministratorAccess", nil).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"IAMFullAccess", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "IAMFullAccess", model.PolicyTypeManaged, "arn:aws:iam::aws:policy/IAMFullAccess", nil).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"PowerUserAccess", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "PowerUserAccess", model.PolicyTypeManaged, "arn:aws:iam::aws:policy/PowerUserAccess", nil).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"inline Action *", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "mciam-t045-star", model.PolicyTypeInline, "", adminDoc("*")).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"inline Action iam:* (배열)", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "mciam-t045-iam", model.PolicyTypeInline, "", adminDoc([]interface{}{"s3:GetObject", "IAM:*"})).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"inline NotAction", func(t *testing.T, f *bindingFixture) (uint, uint) {
			doc := map[string]interface{}{"Statement": map[string]interface{}{"Effect": "Allow", "NotAction": "s3:*", "Resource": "*"}}
			return f.role.ID, f.policy(t, "mciam-t045-notaction", model.PolicyTypeInline, "", doc).ID
		}, http.StatusForbidden, "forbidden_policy"},
		{"custom ARN 없음(AWS 실체 없는 이전 정의)", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "c", model.PolicyTypeCustom, "", nil).ID
		}, http.StatusBadRequest, "invalid_request"},
		{"inline 이 이미 다른 Role 에 연결됨", func(t *testing.T, f *bindingFixture) (uint, uint) {
			p := f.policy(t, "mciam-t045-shared", model.PolicyTypeInline, "", adminDoc("s3:GetObject"))
			other := seedBindingRole(t, f.db, "mciam-t045-other", &f.cfg.ID)
			require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: other.ID, CspPolicyID: p.ID, AwsStatus: model.PolicyAwsStatusApplied}).Error)
			return f.role.ID, p.ID
		}, http.StatusBadRequest, "invalid_request"},
		{"managed ARN 없음", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "m", model.PolicyTypeManaged, "", nil).ID
		}, http.StatusBadRequest, "invalid_request"},
		{"inline 문서 없음", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "mciam-t045-nodoc", model.PolicyTypeInline, "", nil).ID
		}, http.StatusBadRequest, "invalid_request"},
		{"inline 이름 규칙 위반", func(t *testing.T, f *bindingFixture) (uint, uint) {
			return f.role.ID, f.policy(t, "bad name", model.PolicyTypeInline, "", adminDoc("s3:GetObject")).ID
		}, http.StatusBadRequest, "invalid_request"},
		{"계정 불일치", func(t *testing.T, f *bindingFixture) (uint, uint) {
			other := &model.CspAccount{Name: "other", CspType: "aws", AccountInfo: map[string]string{"account_id": "222222222222"}}
			require.NoError(t, f.db.Create(other).Error)
			p := &model.CspPolicy{Name: "p", CspAccountID: other.ID, PolicyType: model.PolicyTypeManaged, PolicyArn: "arn:aws:iam::222222222222:policy/x"}
			require.NoError(t, f.db.Create(p).Error)
			return f.role.ID, p.ID
		}, http.StatusBadRequest, "invalid_request"},
		{"소속 Config 없음 + 활성 Config 2개", func(t *testing.T, f *bindingFixture) (uint, uint) {
			seedIdpConfig(t, f.db, "aws-oidc-2", "aws", model.AuthMethodOIDC, true, map[string]string{"role_arn": "arn:aws:iam::111111111111:role/mciam-mgmt2"})
			r := seedBindingRole(t, f.db, "mciam-t045-nocfg", nil)
			return r.ID, f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil).ID
		}, http.StatusBadRequest, "invalid_request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBindingFixture(t)
			roleID, policyID := tc.setup(t, f)
			_, err := f.svc.AttachPolicyToRole(roleID, policyID)
			requireBindingError(t, err, tc.status, tc.code)
			assert.Empty(t, f.api.calls)
			assert.Nil(t, f.mapping(t, roleID, policyID), "대상 Role 매핑 없음")
		})
	}
}

func TestPolicyBinding_DetachGuards(t *testing.T) {
	f := newBindingFixture(t)
	mgmt := seedBindingRole(t, f.db, "mciam-platformadmin", &f.cfg.ID)
	shared := seedBindingRole(t, f.db, "shared-role", &f.cfg.ID)
	p := f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil)
	for _, r := range []*model.CspRole{mgmt, shared} {
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: r.ID, CspPolicyID: p.ID}).Error)
	}
	_, err := f.svc.DetachPolicyFromRole(mgmt.ID, p.ID)
	requireBindingError(t, err, http.StatusConflict, "protected")
	_, err = f.svc.DetachPolicyFromRole(shared.ID, p.ID)
	requireBindingError(t, err, http.StatusForbidden, "forbidden_policy")
	assert.Empty(t, f.api.calls)
	assert.EqualValues(t, 2, f.mappingCount(t))
}

func TestPolicyBinding_RoleWithoutConfigUsesOnlyActiveConfig(t *testing.T) {
	f := newBindingFixture(t)
	r := seedBindingRole(t, f.db, "mciam-t045-nocfg", nil)
	p := f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil)
	res, err := f.svc.AttachPolicyToRole(r.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PolicyBindingApplied, res.Result)
}

// DB 쓰기가 실패하면 500, AWS 는 반대 호출로 되돌린다
func TestPolicyBinding_DbFailureCompensates(t *testing.T) {
	failMappingWrites := func(t *testing.T, db *gorm.DB, op string) {
		boom := func(tx *gorm.DB) {
			if tx.Statement.Table == "mcmp_csp_role_policy_mappings" {
				_ = tx.AddError(errors.New("db down"))
			}
		}
		switch op {
		case "create":
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_mapping_create", boom))
		case "update":
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:fail_mapping_update", boom))
		case "delete":
			require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:fail_mapping_delete", boom))
		}
	}

	t.Run("attach: 새 매핑 저장 실패 → detach 보상", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil)
		failMappingWrites(t, f.db, "create")
		_, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
		requireBindingError(t, err, http.StatusInternalServerError, "db_error")
		assert.Contains(t, err.Error(), "reverted")
		assert.Equal(t, []string{"attach:mciam-t045-p1:" + testManagedArn, "detach:mciam-t045-p1:" + testManagedArn}, f.api.calls)
	})
	t.Run("attach: 이미 applied 인 매핑은 보상하지 않는다", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil)
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID, AwsStatus: model.PolicyAwsStatusApplied}).Error)
		failMappingWrites(t, f.db, "update")
		_, err := f.svc.AttachPolicyToRole(f.role.ID, p.ID)
		requireBindingError(t, err, http.StatusInternalServerError, "db_error")
		assert.Equal(t, []string{"attach:mciam-t045-p1:" + testManagedArn}, f.api.calls)
	})
	t.Run("detach: 행 삭제 실패 → 재연결 보상", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "mciam-t045-inline", model.PolicyTypeInline, "", map[string]interface{}{"Version": "2012-10-17", "Statement": []interface{}{}})
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID, AwsStatus: model.PolicyAwsStatusApplied}).Error)
		failMappingWrites(t, f.db, "delete")
		_, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		requireBindingError(t, err, http.StatusInternalServerError, "db_error")
		assert.Contains(t, err.Error(), "reverted")
		assert.Equal(t, []string{"delete:mciam-t045-p1:mciam-t045-inline", "put:mciam-t045-p1:mciam-t045-inline"}, f.api.calls)
	})
	t.Run("detach: AWS 에 없던(NoSuchEntity) 경우는 보상하지 않는다", func(t *testing.T) {
		f := newBindingFixture(t)
		p := f.policy(t, "p", model.PolicyTypeManaged, testManagedArn, nil)
		require.NoError(t, f.db.Create(&model.CspRolePolicyMapping{CspRoleID: f.role.ID, CspPolicyID: p.ID}).Error)
		f.api.detachErr = noSuchEntity
		failMappingWrites(t, f.db, "delete")
		_, err := f.svc.DetachPolicyFromRole(f.role.ID, p.ID)
		requireBindingError(t, err, http.StatusInternalServerError, "db_error")
		assert.Len(t, f.api.calls, 1)
	})
}

func TestGetRolePoliciesWithStatus(t *testing.T) {
	f := newBindingFixture(t)
	ok := f.policy(t, "ok", model.PolicyTypeManaged, testManagedArn, nil)
	bad := f.policy(t, "bad", model.PolicyTypeManaged, "arn:aws:iam::111111111111:policy/missing", nil)
	_, err := f.svc.AttachPolicyToRole(f.role.ID, ok.ID)
	require.NoError(t, err)
	f.api.attachErr = noSuchEntity
	_, err = f.svc.AttachPolicyToRole(f.role.ID, bad.ID)
	require.NoError(t, err)

	list, err := f.svc.GetRolePoliciesWithStatus(f.role.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	byName := map[string]*model.CspRolePolicy{}
	for _, p := range list {
		byName[p.Name] = p
	}
	assert.Equal(t, model.PolicyAwsStatusApplied, byName["ok"].AwsStatus)
	assert.Equal(t, model.PolicyAwsStatusFailed, byName["bad"].AwsStatus)
	assert.NotEmpty(t, byName["bad"].LastError)

	// JSON 은 정책 필드와 상태 필드를 한 객체로 펼친다
	b, err := json.Marshal(byName["bad"])
	require.NoError(t, err)
	var flat map[string]interface{}
	require.NoError(t, json.Unmarshal(b, &flat))
	assert.Equal(t, "bad", flat["name"])
	assert.Equal(t, "failed", flat["aws_status"])
}
