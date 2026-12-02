package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/operatorcontrols"
	"windshift/internal/repository"
	"windshift/internal/repository/actionutil"
	"windshift/internal/sanitize"
	"windshift/internal/utils"

	"uuid"
)

// AssetActionService handles asynchronous asset action execution
type AssetActionService struct {
	db     database.Database
	repo   *repository.AssetActionRepository
	config ActionServiceConfig

	// Action cache: set_id -> enabled actions
	actionCache map[int][]*models.AssetAction
	cacheMu     sync.RWMutex

	durableIngress *DurableAssetActionIngress
	stopChan       chan struct{}
	wg             sync.WaitGroup

	// Dependencies
	notificationService *NotificationService
	chainStore          *ExecutionChainStore
	permissionService   *PermissionService
	assetPermChecker    AssetSetPermissionChecker
	itemCreation        *ItemCreationService

	// Statistics
	eventsProcessed int64
	actionsExecuted int64
	errors          int64
}

// AssetActionExecutionResult is the observable outcome of one action run.
// Execution failures are represented by Status; Error is reserved for
// infrastructure failures that prevent a trustworthy result from being stored.
type AssetActionExecutionResult struct {
	LogID        int                          `json:"log_id"`
	Status       models.ActionExecutionStatus `json:"status"`
	ErrorMessage string                       `json:"error,omitempty"`
}

var assetConditionFieldAliases = map[string]string{
	"title":       "asset_title",
	"description": "asset_description",
	"type_id":     "asset_type_id",
	"status_id":   "asset_status_id",
	"type_name":   "asset_type_name",
	"status_name": "asset_status_name",
}

var assetConditionFields = map[string]struct{}{
	"asset_title":       {},
	"asset_tag":         {},
	"asset_description": {},
	"asset_type_id":     {},
	"asset_status_id":   {},
	"asset_type_name":   {},
	"asset_status_name": {},
}

func canonicalAssetConditionField(fieldName string) (string, bool) {
	if canonical, ok := assetConditionFieldAliases[fieldName]; ok {
		return canonical, true
	}
	_, ok := assetConditionFields[fieldName]
	return fieldName, ok
}

// NewAssetActionService creates a new asset action service
func NewAssetActionService(db database.Database, config ActionServiceConfig, chainStore *ExecutionChainStore) *AssetActionService {
	if chainStore == nil {
		chainStore = NewExecutionChainStore()
	}
	service := &AssetActionService{
		db:             db,
		repo:           repository.NewAssetActionRepository(db),
		config:         config,
		actionCache:    make(map[int][]*models.AssetAction),
		durableIngress: NewDurableAssetActionIngress(db),
		stopChan:       make(chan struct{}),
		chainStore:     chainStore,
		itemCreation:   NewItemCreationService(db, nil),
	}

	// Load initial cache
	if err := service.refreshActionCache(); err != nil {
		slog.Warn("failed to load initial asset action cache", slog.String("component", "asset-actions"), slog.Any("error", err))
	}

	service.wg.Add(1)
	go service.cacheRefresher()

	slog.Debug("asset action service initialized", slog.String("component", "asset-actions"))

	return service
}

// ValidateTaxonomyReferences rejects asset-action definitions that point at a
// type or status outside the action's set. Execution repeats the ownership
// checks so definitions cannot become unsafe if taxonomy data changes later.
func (as *AssetActionService) ValidateTaxonomyReferences(setID int, triggerConfig string, nodes []models.AssetActionNode) error {
	repo := repository.NewAssetRepository(as.db)
	if triggerConfig != "" {
		var config models.AssetTriggerConfig
		if err := json.Unmarshal([]byte(triggerConfig), &config); err != nil {
			return fmt.Errorf("trigger_config: %w", err)
		}
		if config.AssetTypeID != nil {
			belongs, err := repo.AssetTypeBelongsToSet(*config.AssetTypeID, setID)
			if err != nil {
				return fmt.Errorf("validate trigger asset_type_id: %w", err)
			}
			if !belongs {
				return fmt.Errorf("trigger asset_type_id %d does not belong to asset set %d", *config.AssetTypeID, setID)
			}
		}
		for field, statusID := range map[string]*int{
			"from_status_id": config.FromStatusID,
			"to_status_id":   config.ToStatusID,
		} {
			if statusID == nil {
				continue
			}
			belongs, err := repo.StatusBelongsToSet(*statusID, setID)
			if err != nil {
				return fmt.Errorf("validate trigger %s: %w", field, err)
			}
			if !belongs {
				return fmt.Errorf("trigger %s %d does not belong to asset set %d", field, *statusID, setID)
			}
		}
	}
	for i, node := range nodes {
		switch node.NodeType {
		case models.AssetNodeSetStatus:
			var config models.SetStatusNodeConfig
			if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
				return fmt.Errorf("nodes[%d].node_config: %w", i, err)
			}
			if config.StatusID <= 0 {
				return fmt.Errorf("nodes[%d].node_config.status_id must be positive", i)
			}
			belongs, err := repo.StatusBelongsToSet(config.StatusID, setID)
			if err != nil {
				return fmt.Errorf("validate nodes[%d] status_id: %w", i, err)
			}
			if !belongs {
				return fmt.Errorf("nodes[%d].node_config.status_id %d does not belong to asset set %d", i, config.StatusID, setID)
			}
		case models.AssetNodeCondition:
			var config models.ConditionNodeConfig
			if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
				return fmt.Errorf("nodes[%d].node_config: %w", i, err)
			}
			if _, ok := canonicalAssetConditionField(config.FieldName); !ok {
				return fmt.Errorf("nodes[%d].node_config.field_name %q is not a supported asset condition field", i, config.FieldName)
			}
		}
	}
	return nil
}

// SetNotificationService sets the notification service for notify_user actions
func (as *AssetActionService) SetNotificationService(ns *NotificationService) {
	as.notificationService = ns
}

// SetEventCoordinator routes action-driven item creation through the shared
// event pipeline.
func (as *AssetActionService) SetEventCoordinator(ec *EventCoordinator) {
	if as.itemCreation != nil {
		as.itemCreation.SetEmitter(ec)
	}
}

// SetPermissionService wires workspace RBAC for create_item nodes.
func (as *AssetActionService) SetPermissionService(ps *PermissionService) {
	as.permissionService = ps
	if as.itemCreation != nil {
		as.itemCreation.SetPermissionService(ps)
	}
}

// SetItemCreationService shares the canonical item creation pipeline with
// asset action execution.
func (as *AssetActionService) SetItemCreationService(service *ItemCreationService) {
	if service != nil {
		as.itemCreation = service
	}
}

// SetAssetPermissionChecker wires asset-set RBAC for mutating asset nodes and
// recipient visibility checks.
func (as *AssetActionService) SetAssetPermissionChecker(checker AssetSetPermissionChecker) {
	as.assetPermChecker = checker
}

// InvalidateSetCache invalidates the cache for a specific asset set
func (as *AssetActionService) InvalidateSetCache(setID int) {
	actions, err := as.repo.ListEnabledBySet(setID)
	if err != nil {
		slog.Error("failed to reload actions for asset set",
			slog.String("component", "asset-actions"),
			slog.Int("set_id", setID),
			slog.Any("error", err),
		)
		return
	}

	as.cacheMu.Lock()
	if len(actions) > 0 {
		as.actionCache[setID] = actions
	} else {
		delete(as.actionCache, setID)
	}
	as.cacheMu.Unlock()
}

// Stop gracefully shuts down the asset action service
func (as *AssetActionService) Stop() {
	close(as.stopChan)

	done := make(chan struct{})
	go func() {
		as.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		slog.Debug("asset action service stopped successfully", slog.String("component", "asset-actions"))
	case <-time.After(3 * time.Second):
		slog.Warn("asset action service stop timed out after 3s", slog.String("component", "asset-actions"))
	}
}

func (as *AssetActionService) cacheRefresher() {
	defer as.wg.Done()

	ticker := time.NewTicker(as.config.RefreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := as.refreshActionCache(); err != nil {
				slog.Error("failed to refresh asset action cache", slog.String("component", "asset-actions"), slog.Any("error", err))
			}
			as.chainStore.Cleanup()
		case <-as.stopChan:
			return
		}
	}
}

func (as *AssetActionService) refreshActionCache() error {
	rows, err := as.db.Query(`SELECT DISTINCT set_id FROM asset_actions WHERE is_enabled = true`)
	if err != nil {
		return fmt.Errorf("failed to query sets with asset actions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	newCache := make(map[int][]*models.AssetAction)
	var setIDs []int

	for rows.Next() {
		var setID int
		if err := rows.Scan(&setID); err != nil {
			continue
		}
		setIDs = append(setIDs, setID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to iterate sets with asset actions: %w", err)
	}

	for _, setID := range setIDs {
		actions, err := as.repo.ListEnabledBySet(setID)
		if err != nil {
			slog.Error("failed to load asset actions for set",
				slog.String("component", "asset-actions"),
				slog.Int("set_id", setID),
				slog.Any("error", err),
			)
			continue
		}
		newCache[setID] = actions
	}

	as.cacheMu.Lock()
	as.actionCache = newCache
	as.cacheMu.Unlock()

	return nil
}

func (as *AssetActionService) matchesTrigger(action *models.AssetAction, event *models.AssetActionEvent) bool {
	if action.TriggerType != event.EventType {
		return false
	}

	var config models.AssetTriggerConfig
	if action.TriggerConfig != "" {
		if err := json.Unmarshal([]byte(action.TriggerConfig), &config); err != nil {
			slog.Warn("failed to parse asset trigger config",
				slog.String("component", "asset-actions"),
				slog.Int("action_id", action.ID),
				slog.Any("error", err),
			)
			return false
		}
	}

	// Cascade control
	if event.TriggeredByAction && !config.RespondToCascades {
		return false
	}

	if action.TriggerConfig == "" {
		return true
	}

	if config.AssetTypeID != nil {
		assetTypeID := utils.InterfaceToIntPtr(event.NewValues["asset_type_id"])
		if assetTypeID == nil {
			assetTypeID = utils.InterfaceToIntPtr(event.OldValues["asset_type_id"])
		}
		if assetTypeID == nil {
			var typeID int
			if err := as.db.QueryRow(`SELECT asset_type_id FROM assets WHERE id = ?`, event.AssetID).Scan(&typeID); err != nil {
				return false
			}
			assetTypeID = &typeID
		}
		if *assetTypeID != *config.AssetTypeID {
			return false
		}
	}

	if event.EventType == models.AssetTriggerAssetStatusChanged {
		return matchesStatusTransition(config.FromStatusID, config.ToStatusID, event.OldValues, event.NewValues)
	}

	return true
}

func (as *AssetActionService) executeActionWithResult(action *models.AssetAction, event *models.AssetActionEvent, chain *ExecutionChain) (*AssetActionExecutionResult, error) {
	return as.executeActionWithResultForEvent(context.Background(), action, event, chain, "")
}

func (as *AssetActionService) executeActionWithResultForEvent(executionCtx context.Context, action *models.AssetAction, event *models.AssetActionEvent, chain *ExecutionChain, durableEventKey string) (*AssetActionExecutionResult, error) {
	if executionCtx == nil {
		executionCtx = context.Background()
	}
	if err := executionCtx.Err(); err != nil {
		return nil, err
	}
	if action == nil {
		return nil, fmt.Errorf("asset action is required")
	}
	if !action.IsEnabled {
		return nil, fmt.Errorf("asset action %d is disabled", action.ID)
	}
	if event == nil {
		return nil, fmt.Errorf("asset action event is required")
	}
	steps := 0
	maxSteps := 0
	if operatorcontrols.From(as.db).Limits().AutomationStepsPerDay > 0 {
		maxSteps = maxStepsPerFlow
	}
	startTime := time.Now()

	// Get or create execution chain
	chainID := event.ExecutionChainID
	if chainID == "" {
		chainID = uuid.New().String()
		chain = as.chainStore.CreateChain(chainID)
	} else if chain == nil {
		chain = as.chainStore.CreateChain(chainID)
	}

	// Mark this action as executed
	actionKey := fmt.Sprintf("asset:%d", action.ID)
	chain.MarkExecuted(actionKey)

	// Create execution log
	log := &models.AssetActionExecutionLog{
		ActionID:        action.ID,
		AssetID:         &event.AssetID,
		TriggerEvent:    string(event.EventType),
		Status:          models.ActionStatusRunning,
		StartedAt:       startTime,
		DurableEventKey: durableEventKey,
	}
	if durableEventKey != "" {
		existing, loadErr := as.repo.GetExecutionLogByDurableTarget(durableEventKey, action.ID)
		if loadErr == nil {
			if existing.Status == models.ActionStatusCompleted || existing.Status == models.ActionStatusSkipped {
				return &AssetActionExecutionResult{LogID: existing.ID, Status: existing.Status, ErrorMessage: existing.ErrorMessage}, nil
			}
			log.ID = existing.ID
		} else if !errors.Is(loadErr, sql.ErrNoRows) {
			return nil, fmt.Errorf("load durable asset action execution: %w", loadErr)
		}
	}
	if log.ID == 0 {
		logID, err := as.repo.CreateExecutionLog(log)
		if err != nil {
			return nil, fmt.Errorf("create asset action execution log: %w", err)
		}
		log.ID = logID
	}

	// Build execution context
	ctx := &models.AssetActionExecutionContext{
		Context:     executionCtx,
		Action:      action,
		Event:       event,
		Variables:   make(map[string]any),
		StepResults: []models.StepResult{},
		ChainID:     chainID,
	}

	// Populate initial variables
	ctx.Variables["asset_id"] = event.AssetID
	ctx.Variables["set_id"] = event.SetID
	ctx.Variables["actor_user_id"] = event.ActorUserID

	// Load asset data for variable substitution
	as.loadAssetVariables(ctx)

	for k, v := range event.OldValues {
		ctx.Variables["old_"+k] = v
	}
	for k, v := range event.NewValues {
		ctx.Variables["new_"+k] = v
	}

	// Execute nodes
	_, err := actionutil.RunFlow(executionCtx, action.Nodes, action.Edges, actionutil.FlowOptions{
		TriggerNodeType:   string(models.AssetNodeTrigger),
		MaxSteps:          maxSteps,
		BudgetExceededErr: errStepBudgetExceeded,
		TotalSteps:        &steps,
		AdmitStep:         automationStepAdmission(as.db),
		OnStep:            func(step *models.StepResult) { ctx.StepResults = append(ctx.StepResults, *step) },
	}, func(node *models.AssetActionNode, step *models.StepResult, _ func(int)) error {
		if err := as.executeNode(node, ctx, step); err != nil {
			slog.Warn("asset action node execution failed",
				slog.String("component", "asset-actions"),
				slog.Int("node_id", node.ID),
				slog.String("node_type", string(node.NodeType)),
				slog.Any("error", err),
			)
			return err
		}
		return nil
	})
	if err != nil {
		completedAt := time.Now()
		if errors.Is(err, actionutil.ErrCycleDetected) {
			log.Status = models.ActionStatusFailed
			log.ErrorMessage = fmt.Sprintf("failed to sort nodes: %v", err)
			log.CompletedAt = &completedAt
			if logErr := as.repo.UpdateExecutionLog(log); logErr != nil {
				slog.Error("failed to update asset execution log", slog.Any("error", logErr))
			}
			return &AssetActionExecutionResult{
				LogID:        log.ID,
				Status:       log.Status,
				ErrorMessage: log.ErrorMessage,
			}, fmt.Errorf("failed to topologically sort nodes: %w", err)
		}
		// Canceled mid-step; the runner already recorded the in-flight step.
		log.CompletedAt, log.Status, log.ErrorMessage, log.ExecutionTrace = actionutil.FinalizeExecutionLog(ctx.StepResults)
		if logErr := as.repo.UpdateExecutionLog(log); logErr != nil {
			return nil, fmt.Errorf("cancel asset action execution log: %w", logErr)
		}
		return &AssetActionExecutionResult{LogID: log.ID, Status: log.Status, ErrorMessage: log.ErrorMessage}, err
	}

	// Update execution log
	log.CompletedAt, log.Status, log.ErrorMessage, log.ExecutionTrace = actionutil.FinalizeExecutionLog(ctx.StepResults)
	if len(ctx.StepResults) == 0 {
		log.Status = models.ActionStatusSkipped
	}

	if logErr := as.repo.UpdateExecutionLog(log); logErr != nil {
		return nil, fmt.Errorf("update asset action execution log: %w", logErr)
	}

	return &AssetActionExecutionResult{
		LogID:        log.ID,
		Status:       log.Status,
		ErrorMessage: log.ErrorMessage,
	}, nil
}

func (as *AssetActionService) loadAssetVariables(ctx *models.AssetActionExecutionContext) {
	var title, assetTag, description sql.NullString
	var assetTypeID, statusID sql.NullInt64
	var typeName, statusName sql.NullString

	err := as.db.QueryRow(`
		SELECT a.title, a.asset_tag, a.description, a.asset_type_id, a.status_id,
		       COALESCE(t.name, ''), COALESCE(s.name, '')
		FROM assets a
		LEFT JOIN asset_types t ON a.asset_type_id = t.id
		LEFT JOIN asset_statuses s ON a.status_id = s.id
		WHERE a.id = ?
	`, ctx.Event.AssetID).Scan(&title, &assetTag, &description, &assetTypeID, &statusID, &typeName, &statusName)
	if err != nil {
		slog.Debug("failed to load asset for variables",
			slog.String("component", "asset-actions"),
			slog.Int("asset_id", ctx.Event.AssetID),
			slog.Any("error", err),
		)
		return
	}

	if title.Valid {
		ctx.Variables["asset_title"] = title.String
	}
	if assetTag.Valid {
		ctx.Variables["asset_tag"] = assetTag.String
	}
	if description.Valid {
		ctx.Variables["asset_description"] = description.String
	}
	if assetTypeID.Valid {
		ctx.Variables["asset_type_id"] = int(assetTypeID.Int64)
	}
	if statusID.Valid {
		ctx.Variables["asset_status_id"] = int(statusID.Int64)
	}
	if typeName.Valid {
		ctx.Variables["asset_type_name"] = typeName.String
	}
	if statusName.Valid {
		ctx.Variables["asset_status_name"] = statusName.String
	}
}

func (as *AssetActionService) executeNode(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	if string(node.NodeType) == "execute_script" {
		if err := operatorcontrols.From(as.db).Check(operatorcontrols.Scripts); err != nil {
			return err
		}
	}
	switch node.NodeType {
	case models.AssetNodeCreateItem:
		return as.executeCreateItem(node, ctx, stepResult)
	case models.AssetNodeSetField:
		if err := as.authorizeAssetActionMutation(ctx.Event.ActorUserID, ctx.Event.SetID, AssetPermissionKeyEdit); err != nil {
			return err
		}
		return as.executeSetField(node, ctx, stepResult)
	case models.AssetNodeSetStatus:
		if err := as.authorizeAssetActionMutation(ctx.Event.ActorUserID, ctx.Event.SetID, AssetPermissionKeyEdit); err != nil {
			return err
		}
		return as.executeSetStatus(node, ctx, stepResult)
	case models.AssetNodeCondition:
		return as.executeCondition(node, ctx, stepResult)
	case models.AssetNodeNotifyUser:
		return as.executeNotifyUser(node, ctx, stepResult)
	default:
		return fmt.Errorf("unknown asset action node type: %s", node.NodeType)
	}
}

// executeCreateItem creates a work item from an asset action
func (as *AssetActionService) executeCreateItem(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	var config models.CreateItemNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse create_item config: %w", err)
	}
	if err := as.authorizeAssetActionWorkspaceMutation(ctx.Event.ActorUserID, config.WorkspaceID, models.PermissionItemCreate); err != nil {
		return err
	}

	title := as.substituteVariables(config.Title, ctx)
	if title == "" {
		title = "Asset Action: " + fmt.Sprintf("%v", ctx.Variables["asset_title"])
	}
	description := as.substituteVariables(config.Description, ctx)
	sanitize.ApplyAll(
		sanitize.Pair{Target: &title, Policy: sanitize.PlainTextField},
		sanitize.Pair{Target: &description, Policy: sanitize.RichText},
	)
	if title == "" {
		return fmt.Errorf("create_item title is empty after sanitization")
	}

	if as.itemCreation == nil {
		return fmt.Errorf("item creation application service not configured")
	}
	creatorID := ctx.Event.ActorUserID
	itemTypeID := config.ItemTypeID
	result, err := as.itemCreation.CreateWithContext(creatorID, "", ItemCreateInput{
		WorkspaceID: config.WorkspaceID,
		Title:       title,
		Description: description,
		ItemTypeID:  &itemTypeID,
	}, ActionContext{
		TriggeredByAction: true,
		ExecutionChainID:  ctx.ChainID,
		CascadeDepth:      ctx.Event.CascadeDepth + 1,
		SourceApplication: "asset",
	})
	if err != nil {
		return fmt.Errorf("failed to create item: %w", err)
	}
	itemID := result.ID

	stepResult.Output = map[string]any{
		"item_id":      itemID,
		"title":        title,
		"workspace_id": config.WorkspaceID,
	}

	return nil
}

func (as *AssetActionService) authorizeAssetActionMutation(actorUserID, setID int, permissionKey string) error {
	if actorUserID <= 0 {
		return fmt.Errorf("asset action mutation requires an identified actor (set %d)", setID)
	}
	if as.assetPermChecker == nil {
		return fmt.Errorf("asset action mutation blocked: asset permission checker not configured")
	}
	allowed, err := as.assetPermChecker.HasAssetSetPermission(actorUserID, setID, permissionKey)
	if err != nil {
		return fmt.Errorf("failed to check asset set %d permission: %w", setID, err)
	}
	if !allowed {
		return fmt.Errorf("user %d not authorized (%s) on asset set %d", actorUserID, permissionKey, setID)
	}
	return nil
}

func (as *AssetActionService) authorizeAssetActionWorkspaceMutation(actorUserID, workspaceID int, permissionKey string) error {
	if actorUserID <= 0 {
		return fmt.Errorf("asset action workspace mutation requires an identified actor (workspace %d)", workspaceID)
	}
	if as.permissionService == nil {
		return fmt.Errorf("asset action workspace mutation blocked: permission service not configured")
	}
	allowed, err := as.permissionService.HasWorkspacePermission(actorUserID, workspaceID, permissionKey)
	if err != nil {
		return fmt.Errorf("failed to check workspace %d permission: %w", workspaceID, err)
	}
	if !allowed {
		return fmt.Errorf("user %d not authorized (%s) on workspace %d", actorUserID, permissionKey, workspaceID)
	}
	return nil
}

// executeSetField updates an asset's built-in field or custom_field_values
func (as *AssetActionService) executeSetField(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	var config models.SetFieldNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse set_field config: %w", err)
	}

	value := as.substituteVariables(config.Value, ctx)
	value = sanitizeAssetBuiltinFieldValue(config.FieldName, value)

	assetRepo := repository.NewAssetRepository(as.db)
	row, err := assetRepo.FindAssetFullByID(ctx.Event.AssetID)
	if err != nil {
		return fmt.Errorf("load asset for set_field: %w", err)
	}
	current := repository.AssetRowToModel(*row)
	if current.SetID != ctx.Event.SetID {
		return fmt.Errorf("asset %d does not belong to set %d", ctx.Event.AssetID, ctx.Event.SetID)
	}

	var oldValue, newValue any
	patch := AssetMutationPatch{}
	switch config.FieldName {
	case "title":
		oldValue = current.Title
		patch.Title = &value
	case "asset_tag":
		oldValue = current.AssetTag
		patch.AssetTag = &value
	case "description":
		oldValue = current.Description
		patch.Description = &value
	default:
		customFields := make(map[string]any, len(current.CustomFieldValues)+1)
		for key, currentValue := range current.CustomFieldValues {
			customFields[key] = currentValue
		}
		oldValue = customFields[config.FieldName]
		customFields[config.FieldName] = value
		patch.CustomFieldValues = customFields
	}

	assetService := NewAssetService(as.db, assetRepo)
	updated, err := assetService.MutateAsset(
		automationAuditActor(as.db, ctx.Event.ActorUserID, "asset_action"),
		ctx.Event.AssetID,
		patch,
		AssetAutomationContext{
			TriggeredByAction: true,
			ExecutionChainID:  ctx.ChainID,
			CascadeDepth:      ctx.Event.CascadeDepth + 1,
			SourceApplication: "asset",
			CausationEventKey: ctx.Event.CausationEventKey,
		},
	)
	if err != nil {
		return fmt.Errorf("mutate asset field %q: %w", config.FieldName, err)
	}
	switch config.FieldName {
	case "title":
		newValue = updated.Title
	case "asset_tag":
		newValue = updated.AssetTag
	case "description":
		newValue = updated.Description
	default:
		newValue = updated.CustomFieldValues[config.FieldName]
	}
	stepResult.Output = map[string]any{
		"field_name": config.FieldName,
		"old_value":  oldValue,
		"new_value":  newValue,
	}
	return nil
}

// sanitizeAssetBuiltinFieldValue routes a single built-in asset column value
// through sanitizeAssetText — the same choke point CreateAsset/UpdateAsset
// use — so the per-column policies (PlainTextField for title, RichText for
// description, ShortIdentifier for asset_tag) stay defined in exactly one
// place. Non built-in field names pass through unchanged; custom-field
// values get the asset CF text pass instead.
func sanitizeAssetBuiltinFieldValue(fieldName, value string) string {
	var title, description, assetTag string
	switch fieldName {
	case "title":
		title = value
	case "description":
		description = value
	case "asset_tag":
		assetTag = value
	default:
		return value
	}
	sanitizeAssetText(&title, &description, &assetTag)
	switch fieldName {
	case "title":
		return title
	case "description":
		return description
	default:
		return assetTag
	}
}

// executeSetStatus updates an asset's status_id
func (as *AssetActionService) executeSetStatus(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	var config models.SetStatusNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse set_status config: %w", err)
	}
	if config.StatusID <= 0 {
		return fmt.Errorf("set_status requires a positive status_id")
	}
	assetRepo := repository.NewAssetRepository(as.db)
	row, err := assetRepo.FindAssetFullByID(ctx.Event.AssetID)
	if err != nil {
		return fmt.Errorf("load asset for set_status: %w", err)
	}
	current := repository.AssetRowToModel(*row)
	if current.SetID != ctx.Event.SetID {
		return fmt.Errorf("asset %d does not belong to set %d", ctx.Event.AssetID, ctx.Event.SetID)
	}
	oldStatusID := 0
	if current.StatusID != nil {
		oldStatusID = *current.StatusID
	}
	assetService := NewAssetService(as.db, assetRepo)
	if _, err := assetService.MutateAsset(
		automationAuditActor(as.db, ctx.Event.ActorUserID, "asset_action"),
		ctx.Event.AssetID,
		AssetMutationPatch{StatusID: &config.StatusID},
		AssetAutomationContext{
			TriggeredByAction: true,
			ExecutionChainID:  ctx.ChainID,
			CascadeDepth:      ctx.Event.CascadeDepth + 1,
			SourceApplication: "asset",
			CausationEventKey: ctx.Event.CausationEventKey,
		},
	); err != nil {
		return fmt.Errorf("mutate asset status: %w", err)
	}

	stepResult.Output = map[string]any{
		"old_status_id": oldStatusID,
		"new_status_id": config.StatusID,
	}
	return nil
}

// executeCondition evaluates a condition on an asset field
func (as *AssetActionService) executeCondition(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	var config models.ConditionNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse condition config: %w", err)
	}

	canonicalField, ok := canonicalAssetConditionField(config.FieldName)
	if !ok {
		return fmt.Errorf("unsupported asset condition field %q", config.FieldName)
	}

	fieldValue := ctx.Variables[canonicalField]
	if fieldValue == nil {
		fieldValue = ctx.Variables["new_"+canonicalField]
	}
	if fieldValue == nil && canonicalField != config.FieldName {
		fieldValue = ctx.Variables["new_"+config.FieldName]
	}

	result := evaluateAssetActionCondition(fieldValue, config.Operator, config.Value)

	stepResult.Output = map[string]any{
		"condition_result": result,
		"field_name":       canonicalField,
		"field_value":      fieldValue,
		"operator":         config.Operator,
		"compare_value":    config.Value,
	}

	return nil
}

// executeNotifyUser sends notifications
func (as *AssetActionService) executeNotifyUser(node *models.AssetActionNode, ctx *models.AssetActionExecutionContext, stepResult *models.StepResult) error {
	if as.notificationService == nil {
		return fmt.Errorf("notify_user: notification service not configured")
	}

	var config models.NotifyUserNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse notify_user config: %w", err)
	}

	recipients := config.Recipients
	if len(recipients) == 0 && config.RecipientType != "" {
		recipients = []string{config.RecipientType}
	}
	userIDs := []int{}
	for _, recipient := range recipients {
		if id, err := strconv.Atoi(recipient); err == nil && id > 0 {
			userIDs = append(userIDs, id)
		}
	}

	message := as.substituteVariables(config.Message, ctx)
	title := as.substituteVariables(config.Title, ctx)

	deliveredUserIDs, err := as.notificationService.NotifyUsersForAsset(
		userIDs,
		ctx.Event.SetID,
		ctx.Event.AssetID,
		ctx.Event.ActorUserID,
		"action",
		title,
		message,
		config.IncludeLink,
		as.assetPermChecker,
	)
	if err != nil {
		return fmt.Errorf("notify_user failed: %w", err)
	}

	stepResult.Output = map[string]any{
		"recipient_count": len(deliveredUserIDs),
		"recipient_ids":   deliveredUserIDs,
		"title":           title,
		"message":         message,
	}

	return nil
}

// substituteVariables replaces {{variable}} placeholders with actual values,
// including {{today}}/{{now}} and trailing date offsets.
func (as *AssetActionService) substituteVariables(template string, ctx *models.AssetActionExecutionContext) string {
	re := regexp.MustCompile(`\{\{([^}]+)\}\}`)

	return re.ReplaceAllStringFunc(template, func(match string) string {
		varName := strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(match, "}}"), "{{"))
		value, ok := as.resolveAssetExecutionValue(ctx, varName)
		if !ok {
			return match
		}
		formatted, err := stringifyExecutionValue(value, "")
		if err != nil {
			return match
		}
		return formatted
	})
}

// resolveAssetExecutionValue resolves asset paths, the actor id, and the
// today/now builtins, applying a trailing date offset when present. Existing
// context names win so the new syntax cannot shadow them.
func (as *AssetActionService) resolveAssetExecutionValue(ctx *models.AssetActionExecutionContext, expr string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	if value, ok := as.resolveAssetExecutionPath(ctx, expr); ok {
		return value, true
	}
	if base, offset, ok := splitDateOffset(expr); ok {
		if value, ok := as.resolveAssetExecutionBase(ctx, base); ok {
			if shifted, ok := applyDateOffset(value, offset); ok {
				return shifted, true
			}
		}
	}
	return as.resolveAssetExecutionBase(ctx, expr)
}

// resolveAssetExecutionBase falls back to the today/now builtins when the
// asset context has no name for path.
func (as *AssetActionService) resolveAssetExecutionBase(ctx *models.AssetActionExecutionContext, path string) (any, bool) {
	if value, ok := as.resolveAssetExecutionPath(ctx, path); ok {
		return value, true
	}
	return executionNowValue(path)
}

func (as *AssetActionService) resolveAssetExecutionPath(ctx *models.AssetActionExecutionContext, varName string) (any, bool) {
	parts := strings.Split(varName, ".")
	if len(parts) == 2 {
		switch parts[0] {
		case "asset":
			if val, ok := ctx.Variables["asset_"+parts[1]]; ok {
				return val, true
			}
		case "actor":
			if parts[1] == "id" {
				return ctx.Event.ActorUserID, true
			}
		}
	}

	if val, ok := ctx.Variables[varName]; ok {
		return val, true
	}
	return nil, false
}

func evaluateAssetActionCondition(value any, operator, compareValue string) bool {
	strValue := fmt.Sprintf("%v", value)
	if result, handled := evaluateStringActionCondition(strValue, operator, compareValue); handled {
		return result
	}
	switch operator {
	case "gt", ">":
		if numVal, err := strconv.ParseFloat(strValue, 64); err == nil {
			if numCompare, err := strconv.ParseFloat(compareValue, 64); err == nil {
				return numVal > numCompare
			}
		}
		return strValue > compareValue
	case "lt", "<":
		if numVal, err := strconv.ParseFloat(strValue, 64); err == nil {
			if numCompare, err := strconv.ParseFloat(compareValue, 64); err == nil {
				return numVal < numCompare
			}
		}
		return strValue < compareValue
	default:
		return false
	}
}

// ExecuteActionManually executes an asset action manually for a given asset.
func (as *AssetActionService) ExecuteActionManually(action *models.AssetAction, assetID, actorUserID int) error {
	_, err := as.ExecuteActionManuallyWithResult(action, assetID, actorUserID)
	return err
}

// ExecuteActionManuallyWithResult executes an asset action manually and
// returns the same final status persisted in its execution log.
func (as *AssetActionService) ExecuteActionManuallyWithResult(action *models.AssetAction, assetID, actorUserID int) (*AssetActionExecutionResult, error) {
	event := &models.AssetActionEvent{
		EventType:         models.AssetTriggerManual,
		SetID:             action.SetID,
		AssetID:           assetID,
		ActorUserID:       actorUserID,
		OldValues:         map[string]any{},
		NewValues:         map[string]any{},
		TriggeredByAction: false,
		CascadeDepth:      0,
	}

	result, err := as.executeActionWithResult(action, event, nil)
	if err != nil {
		atomic.AddInt64(&as.errors, 1)
		return result, err
	}

	switch result.Status {
	case models.ActionStatusFailed:
		atomic.AddInt64(&as.errors, 1)
	case models.ActionStatusCompleted:
		atomic.AddInt64(&as.actionsExecuted, 1)
	}
	return result, nil
}
