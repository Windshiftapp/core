package services

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"windshift/internal/database"
	"windshift/internal/logger"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/sanitize"
	"windshift/internal/services/actioncatalog"
	"windshift/internal/services/actiontemplates"
)

var ErrActionNotVisible = errors.New("action not visible")
var ErrActionDisabled = errors.New("action is disabled")

type ActionCatalogTrigger struct {
	Type         models.ActionTriggerType `json:"type"`
	Label        string                   `json:"label"`
	Description  string                   `json:"description"`
	ConfigSchema json.RawMessage          `json:"config_schema"`
}

type ActionCatalogNode struct {
	Type         models.ActionNodeType `json:"type"`
	Label        string                `json:"label"`
	Description  string                `json:"description"`
	Category     string                `json:"category"`
	ConfigSchema json.RawMessage       `json:"config_schema"`
	IsIterator   bool                  `json:"is_iterator"`
	Outputs      []string              `json:"outputs"`
}

type ActionCatalogCapability struct {
	ID             int                   `json:"id"`
	Name           string                `json:"name"`
	CapabilityType models.CapabilityType `json:"capability_type"`
}

type ActionCatalog struct {
	Scope        string                    `json:"scope"`
	Triggers     []ActionCatalogTrigger    `json:"triggers"`
	Nodes        []ActionCatalogNode       `json:"nodes"`
	Capabilities []ActionCatalogCapability `json:"capabilities"`
}

type ActionTemplateSummary struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	TriggerType string `json:"trigger_type"`
	NodeCount   int    `json:"node_count"`
	// RequiresCodingAgentBinding tells the picker to require a ready Coding
	// agent selection before applying this template.
	RequiresCodingAgentBinding bool `json:"requires_coding_agent_binding,omitempty"`
}

type ActionApplicationService struct {
	db          database.Database
	repo        *repository.ActionRepository
	revisions   *repository.ActionRevisionRepository
	items       *repository.ItemRepository
	permissions *PermissionService
	definitions *ActionDefinitionService
	runtime     *ActionService
	templates   *ActionTemplateService
}

func NewActionApplicationService(db database.Database, repo *repository.ActionRepository, items *repository.ItemRepository, permissions *PermissionService, runtime *ActionService, assets *AssetService) *ActionApplicationService {
	definitions := NewActionDefinitionService(db, repo, runtime)
	definitions.SetAssetService(assets)
	return &ActionApplicationService{db: db, repo: repo, revisions: repository.NewActionRevisionRepository(db), items: items, permissions: permissions, definitions: definitions, runtime: runtime, templates: NewActionTemplateService(db, repo)}
}

func (s *ActionApplicationService) ListTemplates() []ActionTemplateSummary {
	registry := actiontemplates.Registry()
	result := make([]ActionTemplateSummary, 0, len(registry))
	for _, template := range registry {
		triggerType := template.TriggerType
		if triggerType == "" && len(template.Triggers) > 0 {
			triggerType = template.Triggers[0].Type
		}
		result = append(result, ActionTemplateSummary{
			Key: template.Key, Name: template.Name, Description: template.Description,
			Category: template.Category, TriggerType: string(triggerType), NodeCount: len(template.Nodes),
			RequiresCodingAgentBinding: template.RequiresCodingAgentBinding,
		})
	}
	return result
}

func (s *ActionApplicationService) SetCodingAgentBindingResolver(resolver CodingAgentBindingResolver) {
	s.definitions.SetCodingAgentBindingResolver(resolver)
	s.templates.SetCodingAgentBindingResolver(resolver)
}

func (s *ActionApplicationService) ApplyTemplate(ctx context.Context, userID, workspaceID int, actor AuditActor, key string, bindingID int) (*ApplyToWorkspaceResult, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	template, ok := actiontemplates.Get(key)
	if !ok {
		return nil, repository.ErrNotFound
	}
	if template.RequiresCodingAgentBinding {
		// The action must run under the applying user for SCM credentials, which
		// normal action creation treats as an actor override.
		if err := s.requireSetActor(userID); err != nil {
			return nil, err
		}
	}
	meta := ActionWriteMeta{
		Actor:             actor,
		Source:            models.ActionRevisionSourceTemplate,
		PrimaryActionType: logger.ActionAutomationCreate,
		PrimaryDetails:    map[string]any{"template_key": key, "context": "from_template"},
	}
	result, err := s.templates.ApplyToWorkspaceWithBinding(ctx, key, workspaceID, userID, bindingID, meta)
	if err != nil {
		return nil, err
	}
	if s.runtime != nil {
		s.runtime.InvalidateWorkspaceCache(workspaceID)
	}
	return result, nil
}

func (s *ActionApplicationService) Catalog(userID, workspaceID int) (ActionCatalog, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return ActionCatalog{}, err
	}
	result := ActionCatalog{Scope: "workspace", Triggers: []ActionCatalogTrigger{}, Nodes: []ActionCatalogNode{}, Capabilities: []ActionCatalogCapability{}}
	catalog := actioncatalog.Default()
	for _, trigger := range catalog.Triggers() {
		schema, _ := json.Marshal(trigger.ConfigSchema)
		result.Triggers = append(result.Triggers, ActionCatalogTrigger{Type: trigger.Type, Label: trigger.Label, Description: trigger.Description, ConfigSchema: schema})
	}
	for _, node := range catalog.Nodes() {
		schema, _ := json.Marshal(node.ConfigSchema)
		result.Nodes = append(result.Nodes, ActionCatalogNode{Type: node.Type, Label: node.Label, Description: node.Description, Category: node.Category, ConfigSchema: schema, IsIterator: node.IsIterator, Outputs: node.Outputs})
	}
	capabilities, err := s.repo.ListCapabilitiesForWorkspace(workspaceID, "")
	if err != nil {
		return ActionCatalog{}, err
	}
	for _, capability := range capabilities {
		result.Capabilities = append(result.Capabilities, ActionCatalogCapability{ID: capability.ID, Name: capability.Name, CapabilityType: capability.CapabilityType})
	}
	return result, nil
}

func (s *ActionApplicationService) List(userID, workspaceID int) ([]*models.Action, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	result, err := s.repo.ListByWorkspace(workspaceID)
	if result == nil {
		result = []*models.Action{}
	}
	return result, err
}

func (s *ActionApplicationService) ListManualActions(userID, workspaceID int) ([]*models.Action, error) {
	actions, err := s.repo.ListByWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	result := make([]*models.Action, 0, len(actions))
	for _, action := range actions {
		if !action.IsEnabled || !action.HasManualTrigger() {
			continue
		}
		allowed, err := s.canExecute(userID, workspaceID, action)
		if err != nil {
			return nil, err
		}
		if allowed {
			result = append(result, action)
		}
	}
	return result, nil
}

func (s *ActionApplicationService) Get(userID, workspaceID, actionID int) (*models.Action, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	return s.actionInWorkspace(actionID, workspaceID)
}

func (s *ActionApplicationService) Validate(userID, workspaceID int, input models.CreateActionRequest) (actioncatalog.ValidationErrors, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	if input.ActorUserID != nil {
		if err := s.requireSetActor(userID); err != nil {
			return nil, err
		}
	}
	if _, err := s.validateRoles(requestedTriggers(input.TriggerType, input.TriggerConfig, input.Triggers), input.AllowedRoleIDs); err != nil {
		return nil, err
	}
	input.Name = sanitize.PlainTextField.Sanitize(input.Name)
	input.Description = sanitize.RichText.Sanitize(input.Description)
	errs, err := s.definitions.Validate(workspaceID, actioncatalog.FromCreateRequest(&input))
	if err != nil {
		return nil, err
	}
	return errs, nil
}

func (s *ActionApplicationService) Create(userID, workspaceID int, actor AuditActor, input models.CreateActionRequest) (*models.Action, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	if input.ActorUserID != nil {
		if err := s.requireSetActor(userID); err != nil {
			s.definitions.auditDeniedPrivilegedEdit(actor, &models.Action{WorkspaceID: workspaceID, Name: input.Name}, &PrivilegedActionEditDenied{
				AttemptedFields:    []string{"actor_user_id"},
				RequiredPermission: models.PermissionActionSetActor,
			})
			return nil, err
		}
	}
	roles, err := s.validateRoles(requestedTriggers(input.TriggerType, input.TriggerConfig, input.Triggers), input.AllowedRoleIDs)
	if err != nil {
		return nil, err
	}
	input.Name = sanitize.PlainTextField.Sanitize(input.Name)
	input.Description = sanitize.RichText.Sanitize(input.Description)
	isEnabled := true
	if input.IsEnabled != nil {
		isEnabled = *input.IsEnabled
	}
	action := &models.Action{
		WorkspaceID: workspaceID, Name: input.Name, Description: input.Description, IsEnabled: isEnabled,
		Triggers: requestedTriggers(input.TriggerType, input.TriggerConfig, input.Triggers), CreatedBy: &userID,
		ActorUserID: input.ActorUserID, AllowedRoleIDs: roles,
	}
	action.SetPrimaryTrigger()
	meta := ActionWriteMeta{
		Actor:             actor,
		Source:            models.ActionRevisionSourceCreate,
		PrimaryActionType: logger.ActionAutomationCreate,
	}
	if input.ActorUserID != nil {
		meta.ExtraAudits = append(meta.ExtraAudits, PendingAudit{
			ActionType: logger.ActionAutomationSetActor,
			Details:    map[string]any{"new_actor_user_id": *input.ActorUserID},
		})
	}
	created, validation, err := s.definitions.Create(action, input.Nodes, input.Edges, meta)
	if len(validation) > 0 {
		return nil, &ActionValidationError{Errors: validation}
	}
	return created, err
}

type ActionValidationError struct {
	Errors actioncatalog.ValidationErrors
}

func (e *ActionValidationError) Error() string {
	if len(e.Errors) == 0 {
		return "action definition is invalid"
	}
	return e.Errors[0].Message
}

func (s *ActionApplicationService) Update(userID, workspaceID, actionID int, actor AuditActor, input models.UpdateActionRequest) (*models.Action, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	action, err := s.actionInWorkspace(actionID, workspaceID)
	if err != nil {
		return nil, err
	}
	if input.Name != nil {
		*input.Name = sanitize.PlainTextField.Sanitize(*input.Name)
		action.Name = *input.Name
	}
	if input.Description != nil {
		*input.Description = sanitize.RichText.Sanitize(*input.Description)
		action.Description = *input.Description
	}
	if input.TriggerType != nil || input.TriggerConfig != nil || input.Triggers != nil {
		action.Triggers = updatedActionTriggers(action, input)
		if len(action.Triggers) == 0 {
			// An explicit empty list clears the action's triggers; leaving the
			// old primary columns in place would silently keep it. Clear them
			// so validation reports the missing trigger.
			action.TriggerType = ""
			action.TriggerConfig = ""
		} else {
			action.SetPrimaryTrigger()
		}
	}
	if input.IsEnabled != nil {
		action.IsEnabled = *input.IsEnabled
	}
	if input.AllowedRoleIDs != nil {
		action.AllowedRoleIDs = input.AllowedRoleIDs
	} else if !action.HasManualTrigger() {
		action.AllowedRoleIDs = []int{}
	}
	action.AllowedRoleIDs, err = s.validateRoles(action.EffectiveTriggers(), action.AllowedRoleIDs)
	if err != nil {
		return nil, err
	}
	nodes, edges := action.Nodes, action.Edges
	if input.Nodes != nil {
		nodes, edges = input.Nodes, input.Edges
	}
	definitionTouched := input.Name != nil || input.TriggerType != nil || input.TriggerConfig != nil || input.Triggers != nil || input.Nodes != nil || (input.IsEnabled != nil && *input.IsEnabled)
	meta := ActionWriteMeta{
		Actor:             actor,
		Source:            models.ActionRevisionSourceUpdate,
		PrimaryActionType: logger.ActionAutomationUpdate,
		AuthorizeActor:    s.privilegedEditAuthorizer(userID, privilegedEditFields(input)),
	}
	updated, validation, err := s.definitions.Save(action, nodes, edges, input.Nodes != nil, definitionTouched, input.ActorUserID, meta)
	if len(validation) > 0 {
		return nil, &ActionValidationError{Errors: validation}
	}
	if err != nil {
		var denied *PrivilegedActionEditDenied
		if errors.As(err, &denied) {
			return nil, ErrActionNotVisible
		}
		return nil, err
	}
	return updated, nil
}

// privilegedEditAuthorizer returns the in-transaction authorizer that enforces
// action.set_actor for execution-affecting edits of an actor-configured action.
// It runs after the action row is locked, so a concurrent actor change cannot
// be raced past with a stale read.
func (s *ActionApplicationService) privilegedEditAuthorizer(userID int, attempted []string) func(currentActor, effectiveActor *int, actorChanging bool) error {
	return func(_ *int, effectiveActor *int, actorChanging bool) error {
		if !actorChanging && (effectiveActor == nil || len(attempted) == 0) {
			return nil
		}
		allowed, err := s.permissions.HasGlobalPermission(userID, models.PermissionActionSetActor)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		deniedFields := attempted
		if actorChanging {
			deniedFields = append(append([]string{}, attempted...), "actor_user_id")
		}
		return &PrivilegedActionEditDenied{
			AttemptedFields:    deniedFields,
			RequiredPermission: models.PermissionActionSetActor,
		}
	}
}

// privilegedEditFields lists the execution-affecting fields an update attempts
// to change. It is the safe metadata recorded when the edit is denied.
func privilegedEditFields(input models.UpdateActionRequest) []string {
	fields := make([]string, 0, 5)
	if input.TriggerType != nil {
		fields = append(fields, "trigger_type")
	}
	if input.TriggerConfig != nil {
		fields = append(fields, "trigger_config")
	}
	if input.Triggers != nil {
		fields = append(fields, "triggers")
	}
	if input.Nodes != nil {
		fields = append(fields, "nodes")
	}
	if input.IsEnabled != nil {
		fields = append(fields, "is_enabled")
	}
	if input.AllowedRoleIDs != nil {
		fields = append(fields, "allowed_role_ids")
	}
	return fields
}

func (s *ActionApplicationService) Delete(userID, workspaceID, actionID int, actor AuditActor) error {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return err
	}
	action, err := s.actionInWorkspace(actionID, workspaceID)
	if err != nil {
		return err
	}
	meta := ActionWriteMeta{
		Actor:             actor,
		Source:            "delete",
		PrimaryActionType: logger.ActionAutomationDelete,
	}
	return s.definitions.Delete(action, meta)
}

func (s *ActionApplicationService) Logs(userID, workspaceID, actionID, limit, offset int) ([]*models.ActionExecutionLog, int, error) {
	if _, err := s.Get(userID, workspaceID, actionID); err != nil {
		return nil, 0, err
	}
	result, err := s.repo.GetExecutionLogsByActionID(actionID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM action_execution_logs WHERE action_id = ?", actionID).Scan(&total); err != nil {
		return nil, 0, err
	}
	if result == nil {
		result = []*models.ActionExecutionLog{}
	}
	return result, total, nil
}

// ListRevisions returns the immutable definition history for an action. Access
// is gated on action.manage for the workspace, and the query is scoped by
// workspace, so retained history stays readable after the action is deleted
// without requiring a surviving action row.
func (s *ActionApplicationService) ListRevisions(userID, workspaceID, actionID, limit, offset int) ([]models.ActionDefinitionRevisionSummary, int, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, 0, err
	}
	return s.revisions.ListSummariesByAction(actionID, workspaceID, limit, offset)
}

// GetRevision returns one revision with its full executable snapshot, scoped to
// the workspace so retained history remains accessible after deletion.
func (s *ActionApplicationService) GetRevision(userID, workspaceID, actionID, revisionID int) (*models.ActionDefinitionRevision, error) {
	if err := s.requireManage(userID, workspaceID); err != nil {
		return nil, err
	}
	return s.revisions.GetByIDForAction(revisionID, actionID, workspaceID)
}

func (s *ActionApplicationService) Execute(userID, workspaceID, actionID, itemID int) (models.ActionExecutionStatus, error) {
	action, err := s.actionInWorkspace(actionID, workspaceID)
	if err != nil {
		return "", err
	}
	allowed, err := s.canExecute(userID, workspaceID, action)
	if err != nil || !allowed {
		return "", ErrActionNotVisible
	}
	if !action.IsEnabled {
		return "", ErrActionDisabled
	}
	itemWorkspaceID, err := s.items.GetWorkspaceID(itemID)
	if err != nil || itemWorkspaceID != workspaceID {
		return "", ErrActionNotVisible
	}
	permission := models.PermissionItemEdit
	if action.HasManualTrigger() && len(action.AllowedRoleIDs) > 0 {
		permission = models.PermissionItemView
	}
	if err := s.requireWorkspace(userID, workspaceID, permission); err != nil {
		return "", ErrActionNotVisible
	}
	if s.runtime == nil {
		return "", errors.New("action runtime unavailable")
	}
	err = s.runtime.ExecuteActionManually(action, itemID, userID)
	if errors.Is(err, ErrActionCompletedWithFailedSteps) {
		return models.ActionStatusFailed, nil
	}
	return models.ActionStatusCompleted, err
}

func (s *ActionApplicationService) actionInWorkspace(actionID, workspaceID int) (*models.Action, error) {
	action, err := s.repo.GetByID(actionID)
	if err != nil || action.WorkspaceID != workspaceID {
		return nil, ErrActionNotVisible
	}
	return action, nil
}

func (s *ActionApplicationService) requireManage(userID, workspaceID int) error {
	return s.requireWorkspace(userID, workspaceID, models.PermissionActionManage)
}

func (s *ActionApplicationService) requireWorkspace(userID, workspaceID int, permission string) error {
	allowed, err := s.permissions.HasWorkspacePermission(userID, workspaceID, permission)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrActionNotVisible
	}
	return nil
}

func (s *ActionApplicationService) requireSetActor(userID int) error {
	allowed, err := s.permissions.HasGlobalPermission(userID, models.PermissionActionSetActor)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrActionNotVisible
	}
	return nil
}

func (s *ActionApplicationService) validateRoles(triggers []models.ActionTrigger, roleIDs []int) ([]int, error) {
	manual := false
	for _, trigger := range triggers {
		if trigger.TriggerType == models.ActionTriggerManual {
			manual = true
			break
		}
	}
	if !manual {
		if len(roleIDs) > 0 {
			return nil, &InvalidRequestError{Message: "allowed_role_ids can only be set on manual actions"}
		}
		return []int{}, nil
	}
	seen := map[int]struct{}{}
	result := make([]int, 0, len(roleIDs))
	for _, id := range roleIDs {
		if id <= 0 {
			return nil, &InvalidRequestError{Message: "allowed_role_ids must contain positive role IDs"}
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			result = append(result, id)
		}
	}
	sort.Ints(result)
	exists, err := s.repo.AllowedRoleIDsExist(result)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, &InvalidRequestError{Message: "allowed_role_ids contains an unknown workspace role"}
	}
	return result, nil
}

func (s *ActionApplicationService) canExecute(userID, workspaceID int, action *models.Action) (bool, error) {
	manage, err := s.permissions.HasWorkspacePermission(userID, workspaceID, models.PermissionActionManage)
	if err != nil || manage {
		return manage, err
	}
	if !action.HasManualTrigger() {
		return false, nil
	}
	permission := models.PermissionItemEdit
	if len(action.AllowedRoleIDs) > 0 {
		permission = models.PermissionItemView
	}
	allowed, err := s.permissions.HasWorkspacePermission(userID, workspaceID, permission)
	if err != nil || !allowed || len(action.AllowedRoleIDs) == 0 {
		return allowed, err
	}
	return s.repo.UserHasAllowedRole(action.ID, userID, workspaceID)
}

func sameIntPointer(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// requestedTriggers resolves the trigger list from a create/validate request,
// falling back to the legacy single trigger when the ordered list is absent.
func requestedTriggers(triggerType models.ActionTriggerType, triggerConfig string, triggers []models.ActionTrigger) []models.ActionTrigger {
	if len(triggers) > 0 {
		return normalizeActionTriggers(triggers)
	}
	if triggerType == "" {
		return nil
	}
	return []models.ActionTrigger{{Position: 0, TriggerType: triggerType, TriggerConfig: triggerConfig}}
}

// normalizeActionTriggers re-stamps positions from slice order so storage and
// display agree on the trigger order. It keeps empty trigger types so
// validation rejects them instead of silently dropping a trigger.
func normalizeActionTriggers(triggers []models.ActionTrigger) []models.ActionTrigger {
	normalized := make([]models.ActionTrigger, 0, len(triggers))
	for _, trigger := range triggers {
		normalized = append(normalized, models.ActionTrigger{
			Position:      len(normalized),
			TriggerType:   trigger.TriggerType,
			TriggerConfig: trigger.TriggerConfig,
		})
	}
	return normalized
}

// updatedActionTriggers resolves the trigger list an update should persist: a
// provided list replaces every trigger; legacy trigger_type/trigger_config
// patches edit the primary trigger only; otherwise the existing list stands.
func updatedActionTriggers(action *models.Action, input models.UpdateActionRequest) []models.ActionTrigger {
	if input.Triggers != nil {
		return normalizeActionTriggers(*input.Triggers)
	}
	triggers := action.EffectiveTriggers()
	if len(triggers) == 0 {
		triggers = []models.ActionTrigger{{Position: 0}}
	}
	if input.TriggerType != nil {
		triggers[0].TriggerType = *input.TriggerType
	}
	if input.TriggerConfig != nil {
		triggers[0].TriggerConfig = *input.TriggerConfig
	}
	return normalizeActionTriggers(triggers)
}
