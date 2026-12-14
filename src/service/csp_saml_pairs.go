package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"gorm.io/gorm"
)

// 대상 Role 쌍(사용자용) 관리 (IAM-TECH-058 3단계).
//   - 대상: 소속 IdP Config 에 saml_client_id 가 있는 aws SAML CspRole(서비스 계정 방식으로 발급). 쌍의 SAML 클라이언트는 발급과 같은 userSamlClientID 결과다
//   - 만들기: 매핑을 저장할 때(다시 저장하면 다시 맞춘다), CspRole 의 ARN·SAML 클라이언트가 바뀔 때
//   - 지우기: CspRole 삭제 때와, ARN·SAML 클라이언트가 바뀌어 이전 쌍이 필요 없어졌을 때. 매핑 해제로는 지우지 않는다
//   - 같은 쌍을 다른 기록이 쓰면 Keycloak 의 role·할당은 남기고 기록만 지운다(마지막 사용처가 없어질 때만 지운다)
//   - Keycloak 이 실패해도 저장은 성공으로 두고 기록을 failed 로 남긴다. 재동기화 API 로 다시 맞춘다
//
// 같은 프로세스 안에서는 설정 API 와 같은 잠금으로 순서대로 처리한다. 여러 IAM 인스턴스가 동시에 바꾸는 것은 막지 못한다.

const samlPairSyncAdvice = "POST /api/setup/keycloak-saml/role-pairs/sync"

// SamlPairService 사용자용 Role 쌍 서비스
type SamlPairService struct {
	db      *gorm.DB
	pairs   *repository.CspSamlRolePairRepository
	configs *repository.CspIdpConfigRepository
	kc      samlPairKeycloak
}

// NewSamlPairService 새 SamlPairService 인스턴스 생성
func NewSamlPairService(db *gorm.DB) *SamlPairService {
	return &SamlPairService{db: db, pairs: repository.NewCspSamlRolePairRepository(db), configs: repository.NewCspIdpConfigRepository(db), kc: kcIssuePairs{}}
}

func samlPairContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), keycloakSamlSetupTimeout)
}

// loadRole Role 과 소속 Config(계정 포함). Role 이 없으면 nil
func (s *SamlPairService) loadRole(id uint) (*model.CspRole, error) {
	var role model.CspRole
	err := s.db.Where("id = ?", id).First(&role).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get CSP role %d: %w", id, err)
	}
	if role.CspIdpConfigID != nil {
		cfg, err := s.configs.GetByID(*role.CspIdpConfigID)
		if err != nil {
			return nil, fmt.Errorf("failed to get IdP config of CSP role %d: %w", id, err)
		}
		role.CspIdpConfig = cfg
	}
	return &role, nil
}

func (s *SamlPairService) isMapped(roleID uint) (bool, error) {
	var n int64
	if err := s.db.Model(&model.RoleMasterCspRoleMapping{}).Where("csp_role_id = ?", roleID).Count(&n).Error; err != nil {
		return false, fmt.Errorf("failed to count the mappings of CSP role %d: %w", roleID, err)
	}
	return n > 0, nil
}

// issuePairWant 있어야 할 쌍. client 가 비면 정할 수 없고(reason), reason 만 있으면 Keycloak 을 부르지 않고 failed 로 남긴다
type issuePairWant struct {
	client, pair string
	reason       error
}

// wantIssuePair 서비스 계정 방식이 아니면 nil (쌍이 필요 없다)
func wantIssuePair(role *model.CspRole) *issuePairWant {
	if !samlIssueByServiceAccount(role) {
		return nil
	}
	client, err := userSamlClientID(role)
	if err != nil {
		return &issuePairWant{reason: err}
	}
	return &issuePairWant{client: client, pair: issueSamlPair(role), reason: checkSamlPair(role.IamIdentifier, role.IdpIdentifier)}
}

func (w *issuePairWant) matches(row *model.CspSamlRolePair) bool {
	return w != nil && w.client != "" && row.SamlClientID == w.client && row.Pair == w.pair
}

// clientWarning CspRole 의 SAML 클라이언트가 소속 Config 값과 다르면, 설정 API 가 구성·판정하지 않는 클라이언트라는 것을 알린다
func clientWarning(role *model.CspRole, client string) string {
	cfgClient := idpConfigValue(role.CspIdpConfig, configKeyUserSamlClient)
	if client == "" || client == cfgClient {
		return ""
	}
	return fmt.Sprintf("CSP role %d uses the SAML client %q from its extendedConfig, not %q of its IdP config; POST /api/setup/keycloak-saml configures and checks only the client of the IdP config, so check the token-exchange permission, policy and role list mapper of %q yourself",
		role.ID, client, cfgClient, client)
}

// applyRow 있어야 할 쌍을 Keycloak 에 반영하고 기록을 남긴다
func (s *SamlPairService) applyRow(ctx context.Context, role *model.CspRole, want *issuePairWant, row *model.CspSamlRolePair) (*model.CspSamlRolePair, error) {
	if row == nil {
		var err error
		if row, err = s.pairs.Find(model.SamlPairOwnerCspRole, role.ID, want.client, want.pair); err != nil {
			return nil, err
		}
	}
	if row == nil {
		row = &model.CspSamlRolePair{OwnerType: model.SamlPairOwnerCspRole, OwnerID: role.ID, SamlClientID: want.client, Pair: want.pair}
	}
	row.Purpose, row.ExchangeClientID = model.SamlPairPurposeIssue, SamlExchangeClientIssue
	row.Status, row.LastError = model.SamlPairPending, ""
	if err := s.pairs.Save(row); err != nil {
		return nil, err
	}
	reason, callErr := want.reason, error(nil)
	if reason == nil {
		reason, callErr = s.kc.Ensure(ctx, row, s.pairs.Save)
	}
	row.Status = model.SamlPairApplied
	switch {
	case callErr != nil:
		row.Status, row.LastError = model.SamlPairFailed, callErr.Error()
	case reason != nil:
		row.Status, row.LastError = model.SamlPairFailed, reason.Error()
	}
	if err := s.pairs.Save(row); err != nil {
		return row, err
	}
	return row, nil
}

// removeRow 기록을 지운다. 같은 쌍을 쓰는 다른 기록(removing 에 든 것 제외)이 있으면 Keycloak 은 그대로 두고 IAM 의 소유 표시를 넘긴다
func (s *SamlPairService) removeRow(ctx context.Context, row *model.CspSamlRolePair, removing map[uint]bool) error {
	others, err := s.pairs.ListBySamlPair(row.SamlClientID, row.Pair)
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID == row.ID || removing[o.ID] {
			continue
		}
		if o.KeycloakRoleID == "" || o.KeycloakRoleID == row.KeycloakRoleID {
			o.KeycloakRoleID = row.KeycloakRoleID
			o.RoleCreatedByIam = o.RoleCreatedByIam || row.RoleCreatedByIam
			o.AssignedByIam = o.AssignedByIam || row.AssignedByIam
			if err := s.pairs.Save(o); err != nil {
				return err
			}
		}
		return s.pairs.Delete(row)
	}
	if err := s.kc.Remove(ctx, row); err != nil {
		row.Status, row.LastError = model.SamlPairFailed, "removal failed: "+err.Error()
		if serr := s.pairs.Save(row); serr != nil {
			return errors.Join(err, serr)
		}
		return err
	}
	return s.pairs.Delete(row)
}

func outcomeOf(row *model.CspSamlRolePair) *model.SamlPairOutcome {
	return &model.SamlPairOutcome{Status: row.Status, SamlClientID: row.SamlClientID, Pair: row.Pair, Error: row.LastError}
}

// SyncRolePair 매핑 저장·CspRole 수정 뒤 그 Role 의 쌍을 맞춘다.
// 쌍이 필요 없으면(서비스 계정 방식이 아니거나, 매핑도 기록도 없음) nil 이다. warnings 는 응답에 그대로 넣는다.
func (s *SamlPairService) SyncRolePair(roleID uint) (*model.SamlPairOutcome, []string, error) {
	keycloakSamlSetupMu.Lock()
	defer keycloakSamlSetupMu.Unlock()
	ctx, cancel := samlPairContext()
	defer cancel()

	role, err := s.loadRole(roleID)
	if err != nil || role == nil {
		return nil, nil, err
	}
	want := wantIssuePair(role)
	if want == nil {
		return nil, nil, nil
	}
	rows, err := s.pairs.ListByOwner(model.SamlPairOwnerCspRole, role.ID)
	if err != nil {
		return nil, nil, err
	}
	mapped, err := s.isMapped(role.ID)
	if err != nil {
		return nil, nil, err
	}
	if !mapped && len(rows) == 0 {
		return nil, nil, nil
	}
	var warnings []string
	if want.client == "" {
		msg := fmt.Sprintf("CSP role %s: the SAML role pair was not added: %v", role.Name, want.reason)
		return &model.SamlPairOutcome{Status: model.SamlPairFailed, Error: want.reason.Error()}, []string{msg}, nil
	}
	if w := clientWarning(role, want.client); w != "" {
		warnings = append(warnings, w)
	}
	var current *model.CspSamlRolePair
	removing := map[uint]bool{}
	for _, row := range rows {
		if want.matches(row) {
			current = row
		} else {
			removing[row.ID] = true
		}
	}
	row, err := s.applyRow(ctx, role, want, current)
	if err != nil {
		return nil, warnings, err
	}
	if row.Status != model.SamlPairApplied {
		warnings = append(warnings, fmt.Sprintf("CSP role %s: the SAML role pair could not be added to Keycloak (%s); issuing SAML credentials with this role fails until it is fixed (%s)",
			role.Name, row.LastError, samlPairSyncAdvice))
	}
	// 새 쌍을 반영한 뒤 이전 쌍을 정리한다
	for _, old := range rows {
		if !removing[old.ID] {
			continue
		}
		if err := s.removeRow(ctx, old, removing); err != nil {
			warnings = append(warnings, fmt.Sprintf("CSP role %s: the previous SAML role pair (record %d) could not be removed from Keycloak: %v; retry with %s",
				role.Name, old.ID, err, samlPairSyncAdvice))
		}
	}
	return outcomeOf(row), warnings, nil
}

// RemoveRolePairs CspRole 삭제 전에 그 Role 의 쌍을 모두 정리한다. 실패해도 삭제는 계속하고 warnings 로 알린다(기록은 남아 재동기화로 다시 시도한다)
func (s *SamlPairService) RemoveRolePairs(roleID uint) (removed int, warnings []string) {
	keycloakSamlSetupMu.Lock()
	defer keycloakSamlSetupMu.Unlock()
	ctx, cancel := samlPairContext()
	defer cancel()

	rows, err := s.pairs.ListByOwner(model.SamlPairOwnerCspRole, roleID)
	if err != nil {
		return 0, []string{fmt.Sprintf("the SAML role pairs of CSP role %d could not be checked: %v; check them with %s", roleID, err, samlPairSyncAdvice)}
	}
	removing := map[uint]bool{}
	for _, row := range rows {
		removing[row.ID] = true
	}
	for _, row := range rows {
		if err := s.removeRow(ctx, row, removing); err != nil {
			warnings = append(warnings, fmt.Sprintf("the SAML role pair of CSP role %d (record %d) could not be removed from Keycloak: %v; it is retried by %s", roleID, row.ID, err, samlPairSyncAdvice))
			continue
		}
		removed++
	}
	return removed, warnings
}

// planned 재동기화 계획 한 줄
type plannedPair struct {
	item *model.SamlPairSyncItem
	role *model.CspRole
	want *issuePairWant
	row  *model.CspSamlRolePair
}

// Resync DB 의 매핑·CspRole 로 있어야 할 쌍을 계산해 Keycloak 과 기록을 맞춘다. dryRun 이면 계획만 돌려준다
func (s *SamlPairService) Resync(dryRun bool) (*model.SamlPairSyncResult, error) {
	keycloakSamlSetupMu.Lock()
	defer keycloakSamlSetupMu.Unlock()
	ctx, cancel := samlPairContext()
	defer cancel()

	return s.resync(ctx, dryRun, nil)
}

// resync 계획을 세우고 적용한다. only 가 있으면 그 Role(지워지지 않은 것)만 다룬다. 잠금은 호출자가 잡는다
func (s *SamlPairService) resync(ctx context.Context, dryRun bool, only func(*model.CspRole) bool) (*model.SamlPairSyncResult, error) {
	plan, warnings, err := s.plan(ctx, only)
	if err != nil {
		return nil, err
	}
	res := &model.SamlPairSyncResult{DryRun: dryRun, Items: []*model.SamlPairSyncItem{}, Warnings: warnings}
	removing := map[uint]bool{}
	for _, p := range plan {
		if p.item.Action == model.SamlPairActionRemove {
			removing[p.row.ID] = true
		}
	}
	for _, p := range plan {
		res.Items = append(res.Items, p.item)
		switch {
		case p.item.Action != model.SamlPairActionCreate && p.item.Action != model.SamlPairActionRepair && p.item.Action != model.SamlPairActionRemove:
			p.item.Result = model.SamlPairResultUnchanged
		case dryRun:
			p.item.Result = model.SamlPairResultPlanned
		case p.item.Action == model.SamlPairActionRemove:
			if err := s.removeRow(ctx, p.row, removing); err != nil {
				p.item.Result, p.item.Error = model.SamlPairResultFailed, err.Error()
			} else {
				p.item.Result = model.SamlPairResultRemoved
			}
		default:
			row, err := s.applyRow(ctx, p.role, p.want, p.row)
			switch {
			case err != nil:
				p.item.Result, p.item.Error = model.SamlPairResultFailed, err.Error()
			case row.Status != model.SamlPairApplied:
				p.item.RecordID = row.ID
				p.item.Result, p.item.Error = model.SamlPairResultFailed, row.LastError
			default:
				p.item.RecordID = row.ID
				p.item.Result = model.SamlPairResultApplied
			}
		}
	}
	return res, nil
}

// plan 매핑된 CspRole 과 기록이 있는 CspRole 을 모두 보고 할 일을 정한다 (읽기만). only 가 있으면 그 Role 만 본다
func (s *SamlPairService) plan(ctx context.Context, only func(*model.CspRole) bool) ([]*plannedPair, []string, error) {
	var mapped []uint
	if err := s.db.Model(&model.RoleMasterCspRoleMapping{}).Distinct().Pluck("csp_role_id", &mapped).Error; err != nil {
		return nil, nil, fmt.Errorf("failed to list mapped CSP roles: %w", err)
	}
	owners, err := s.pairs.OwnerIDs(model.SamlPairOwnerCspRole)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list SAML role pair records: %w", err)
	}
	isMapped := map[uint]bool{}
	ids := map[uint]bool{}
	for _, id := range mapped {
		isMapped[id], ids[id] = true, true
	}
	for _, id := range owners {
		ids[id] = true
	}
	sorted := make([]uint, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	var plan []*plannedPair
	var warnings []string
	add := func(role *model.CspRole, roleID uint, want *issuePairWant, row *model.CspSamlRolePair, action, reason string) {
		item := &model.SamlPairSyncItem{CspRoleID: roleID, Action: action, Reason: reason}
		if role != nil {
			item.CspRoleName = role.Name
		}
		if row != nil {
			item.RecordID, item.SamlClientID, item.Pair = row.ID, row.SamlClientID, row.Pair
		} else if want != nil {
			item.SamlClientID, item.Pair = want.client, want.pair
		}
		plan = append(plan, &plannedPair{item: item, role: role, want: want, row: row})
	}
	for _, id := range sorted {
		role, err := s.loadRole(id)
		if err != nil {
			return nil, nil, err
		}
		if only != nil && (role == nil || !only(role)) {
			continue
		}
		rows, err := s.pairs.ListByOwner(model.SamlPairOwnerCspRole, id)
		if err != nil {
			return nil, nil, err
		}
		if role == nil {
			for _, row := range rows {
				add(nil, id, nil, row, model.SamlPairActionRemove, "the CSP role was deleted")
			}
			continue
		}
		want := wantIssuePair(role)
		if want == nil {
			for _, row := range rows {
				add(role, id, nil, row, model.SamlPairActionKeep, "the IdP config of the CSP role has no saml_client_id (credentials are issued with the password grant); the pair is kept")
			}
			continue
		}
		if want.client == "" {
			for _, row := range rows {
				add(role, id, nil, row, model.SamlPairActionKeep, "the SAML client cannot be decided; the pair is kept")
			}
			if isMapped[id] {
				add(role, id, want, nil, model.SamlPairActionSkip, want.reason.Error())
			}
			continue
		}
		if w := clientWarning(role, want.client); w != "" && isMapped[id] {
			warnings = append(warnings, w)
		}
		var current *model.CspSamlRolePair
		for _, row := range rows {
			if want.matches(row) {
				current = row
				continue
			}
			add(role, id, nil, row, model.SamlPairActionRemove, "the role ARN, provider ARN or SAML client of the CSP role changed; the pair is no longer used")
		}
		switch {
		case want.reason != nil && (current != nil || isMapped[id]):
			add(role, id, want, current, model.SamlPairActionSkip, want.reason.Error())
		case current == nil && isMapped[id]:
			add(role, id, want, nil, model.SamlPairActionCreate, "the CSP role is mapped but has no SAML role pair record")
		case current != nil:
			if current.Status != model.SamlPairApplied {
				add(role, id, want, current, model.SamlPairActionRepair, fmt.Sprintf("the record is %s: %s", current.Status, current.LastError))
				continue
			}
			problem, err := s.kc.Problem(ctx, current)
			switch {
			case err != nil:
				add(role, id, want, current, model.SamlPairActionSkip, "Keycloak could not be checked: "+err.Error())
			case problem != "":
				add(role, id, want, current, model.SamlPairActionRepair, problem)
			default:
				add(role, id, want, current, model.SamlPairActionNone, "")
			}
		}
	}
	if len(plan) == 0 {
		log.Printf("[INFO] SAML role pair resync: nothing to do")
	}
	return plan, warnings, nil
}

// configIssueClient Config 가 서비스 계정 방식 발급 대상이면(활성 aws SAML 이고 saml_client_id 가 있음) 그 사용자용 클라이언트
func configIssueClient(cfg *model.CspIdpConfig) string {
	if cfg == nil || !cfg.IsActive || !isAwsSamlConfig(cfg) {
		return ""
	}
	return idpConfigValue(cfg, configKeyUserSamlClient)
}

// SyncAfterConfigSave IdP Config 를 저장한 뒤 그 Config 의 매핑된 CspRole 쌍을 재동기화와 같은 코드로 맞춘다 (IAM-TECH-058, 전환 A).
// 저장 결과로 서비스 계정 방식 대상이 되었거나 사용자용 클라이언트가 바뀐 경우에만 실행하고(그 밖은 nil, Keycloak 호출 없음),
// 값을 지워 기존 방식으로 돌아갈 때는 쌍을 지우지 않는다. Keycloak 이 실패해도 저장은 이미 끝났고 warnings 로 알린다.
func (s *SamlPairService) SyncAfterConfigSave(before *model.CspIdpConfig, configID uint) *model.SamlPairConfigSync {
	after, err := s.configs.GetByID(configID)
	if err != nil || after == nil {
		if err != nil {
			log.Printf("[WARN] IdP config %d: SAML role pair sync skipped: %v", configID, err)
		}
		return nil
	}
	client := configIssueClient(after)
	if client == "" || client == configIssueClient(before) {
		return nil
	}

	keycloakSamlSetupMu.Lock()
	defer keycloakSamlSetupMu.Unlock()
	ctx, cancel := samlPairContext()
	defer cancel()

	out := &model.SamlPairConfigSync{Items: []*model.SamlPairSyncItem{}, Warnings: []string{}}
	res, err := s.resync(ctx, false, func(role *model.CspRole) bool {
		return role.CspIdpConfigID != nil && *role.CspIdpConfigID == configID
	})
	if err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("the SAML role pairs of IdP config %d could not be synced: %v; retry with %s {\"dryRun\":false}", configID, err, samlPairSyncAdvice))
	} else {
		out.Items = res.Items
		out.Warnings = append(out.Warnings, res.Warnings...)
		for _, it := range res.Items {
			switch {
			case it.Result == model.SamlPairResultFailed:
				out.Warnings = append(out.Warnings, fmt.Sprintf("CSP role %d (%s): the SAML role pair could not be synced (%s); issuing SAML credentials with this role fails until it is fixed; retry with %s {\"dryRun\":false}",
					it.CspRoleID, it.CspRoleName, it.Error, samlPairSyncAdvice))
			case it.Action == model.SamlPairActionSkip:
				out.Warnings = append(out.Warnings, fmt.Sprintf("CSP role %d (%s): the SAML role pair was not synced (%s); fix it and retry with %s {\"dryRun\":false}",
					it.CspRoleID, it.CspRoleName, it.Reason, samlPairSyncAdvice))
			}
		}
	}
	// 교환 policy 가 정상이 아니면 쌍이 있어도 교환이 막히므로, 설정 API 를 다시 실행하라고 알린다 (policy 는 바꾸지 않는다)
	if w, err := s.kc.PolicyWarning(ctx, client); err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("the token-exchange settings of the SAML client %s could not be checked: %v; run POST /api/setup/keycloak-saml to check them", client, err))
	} else if w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	return out
}
