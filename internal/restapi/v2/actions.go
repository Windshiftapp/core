package v2

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/services"
	"windshift/internal/services/actioncatalog"
)

func registerActionRoutes(builder *routeBuilder, actions actionApplication) {
	builder.Read("/action-templates", AuthAuthenticated, []string{"actions:read"}, listActionTemplates(actions))
	builder.RawDocumentOptional[applyActionTemplateRequest, *services.ApplyToWorkspaceResult](
		http.MethodPost, "/workspaces/{workspace_id}/action-templates/{template_key}/apply", http.StatusCreated,
		"application/json", AuthAuthenticated, []string{"actions:write"}, applyActionTemplate(actions),
	)
	builder.Read("/workspaces/{workspace_id}/action-catalog", AuthAuthenticated, []string{"actions:read"}, actionCatalog(actions))
	builder.JSON(http.MethodPost, "/workspaces/{workspace_id}/actions/validate", http.StatusOK, false, AuthAuthenticated, []string{"actions:write"}, validateAction(actions))
	builder.Read("/workspaces/{workspace_id}/actions", AuthAuthenticated, []string{"actions:read"}, listActions(actions))
	builder.JSON(http.MethodPost, "/workspaces/{workspace_id}/actions", http.StatusCreated, false, AuthAuthenticated, []string{"actions:write"}, createAction(actions))
	builder.Read("/workspaces/{workspace_id}/actions/{action_id}", AuthAuthenticated, []string{"actions:read"}, getAction(actions))
	builder.JSON(http.MethodPatch, "/workspaces/{workspace_id}/actions/{action_id}", http.StatusOK, true, AuthAuthenticated, []string{"actions:write"}, updateAction(actions))
	builder.Command(http.MethodDelete, "/workspaces/{workspace_id}/actions/{action_id}", AuthAuthenticated, []string{"actions:write"}, deleteAction(actions))
	builder.JSON(http.MethodPost, "/workspaces/{workspace_id}/actions/{action_id}/execute", http.StatusOK, false, AuthAuthenticated, []string{"actions:write"}, executeAction(actions))
	builder.Page("/workspaces/{workspace_id}/actions/{action_id}/logs", AuthAuthenticated, []string{"actions:read"}, actionLogs(actions))
	builder.Page("/workspaces/{workspace_id}/actions/{action_id}/revisions", AuthAuthenticated, []string{"actions:read"}, actionRevisions(actions))
	builder.Read("/workspaces/{workspace_id}/actions/{action_id}/revisions/{revision_id}", AuthAuthenticated, []string{"actions:read"}, actionRevision(actions))
}

func listActionTemplates(actions actionApplication) readOperation[[]services.ActionTemplateSummary] {
	return func(_ *http.Request) ([]services.ActionTemplateSummary, error) {
		return actions.ListTemplates(), nil
	}
}

// applyActionTemplateRequest is the optional apply body. Older callers send
// no body; templates that require a Coding agent reject binding_id 0.
type applyActionTemplateRequest struct {
	BindingID int `json:"binding_id,omitempty"`
}

func decodeOptionalJSON(r *http.Request, target any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return newError(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
	}
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return newError(http.StatusBadRequest, "invalid_request", "Request body could not be read")
	}
	if len(body) > maxBody {
		return newError(http.StatusRequestEntityTooLarge, "payload_too_large", "Request body exceeds 1 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return newError(http.StatusBadRequest, "invalid_request", "Request body is not valid JSON")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return newError(http.StatusBadRequest, "invalid_request", "Request body must contain one JSON value")
	}
	return nil
}

func applyActionTemplate(actions actionApplication) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		user, workspaceID, _, err := actionTarget(r, false)
		if err != nil {
			return err
		}
		key := strings.TrimSpace(r.PathValue("template_key"))
		if key == "" {
			return newError(http.StatusBadRequest, "invalid_request", "template_key is required")
		}
		var input applyActionTemplateRequest
		if err := decodeOptionalJSON(r, &input); err != nil {
			return err
		}
		result, err := actions.ApplyTemplate(r.Context(), user.ID, workspaceID, auditActor(r, user), key, input.BindingID)
		if err != nil {
			return actionError(err)
		}
		return writeDocument(w, http.StatusCreated, result)
	}
}

type actionValidationResponse struct {
	Errors actioncatalog.ValidationErrors `json:"errors"`
}

type actionExecuteRequest struct {
	ItemID int `json:"item_id"`
}

type actionExecuteResponse struct {
	Status models.ActionExecutionStatus `json:"status"`
}

func actionCatalog(actions actionApplication) readOperation[services.ActionCatalog] {
	return func(r *http.Request) (services.ActionCatalog, error) {
		user, workspaceID, _, err := actionTarget(r, false)
		if err != nil {
			return services.ActionCatalog{}, err
		}
		result, err := actions.Catalog(user.ID, workspaceID)
		return result, actionError(err)
	}
}

func validateAction(actions actionApplication) jsonOperation[models.CreateActionRequest, actionValidationResponse] {
	return func(r *http.Request, input models.CreateActionRequest) (actionValidationResponse, error) {
		user, workspaceID, _, err := actionTarget(r, false)
		if err != nil {
			return actionValidationResponse{}, err
		}
		errs, err := actions.Validate(user.ID, workspaceID, input)
		if err != nil {
			return actionValidationResponse{}, actionError(err)
		}
		if errs == nil {
			errs = actioncatalog.ValidationErrors{}
		}
		return actionValidationResponse{Errors: errs}, nil
	}
}

func listActions(actions actionApplication) readOperation[[]*models.Action] {
	return func(r *http.Request) ([]*models.Action, error) {
		user, workspaceID, _, err := actionTarget(r, false)
		if err != nil {
			return nil, err
		}
		result, err := actions.List(user.ID, workspaceID)
		return result, actionError(err)
	}
}

func getAction(actions actionApplication) readOperation[*models.Action] {
	return func(r *http.Request) (*models.Action, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return nil, err
		}
		result, err := actions.Get(user.ID, workspaceID, actionID)
		return result, actionError(err)
	}
}

func createAction(actions actionApplication) jsonOperation[models.CreateActionRequest, *models.Action] {
	return func(r *http.Request, input models.CreateActionRequest) (*models.Action, error) {
		user, workspaceID, _, err := actionTarget(r, false)
		if err != nil {
			return nil, err
		}
		result, err := actions.Create(user.ID, workspaceID, auditActor(r, user), input)
		return result, actionError(err)
	}
}

func updateAction(actions actionApplication) jsonOperation[models.UpdateActionRequest, *models.Action] {
	return func(r *http.Request, input models.UpdateActionRequest) (*models.Action, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return nil, err
		}
		result, err := actions.Update(user.ID, workspaceID, actionID, auditActor(r, user), input)
		return result, actionError(err)
	}
}

func deleteAction(actions actionApplication) commandOperation {
	return func(r *http.Request) error {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return err
		}
		return actionError(actions.Delete(user.ID, workspaceID, actionID, auditActor(r, user)))
	}
}

func executeAction(actions actionApplication) jsonOperation[actionExecuteRequest, actionExecuteResponse] {
	return func(r *http.Request, input actionExecuteRequest) (actionExecuteResponse, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return actionExecuteResponse{}, err
		}
		if input.ItemID <= 0 {
			return actionExecuteResponse{}, newError(http.StatusBadRequest, "invalid_request", "item_id is required")
		}
		status, err := actions.Execute(user.ID, workspaceID, actionID, input.ItemID)
		return actionExecuteResponse{Status: status}, actionError(err)
	}
}

func actionLogs(actions actionApplication) pageOperation[*models.ActionExecutionLog] {
	return func(r *http.Request) ([]*models.ActionExecutionLog, Pagination, int, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return nil, Pagination{}, 0, err
		}
		page, err := ParsePage(r)
		if err != nil {
			return nil, Pagination{}, 0, err
		}
		result, total, err := actions.Logs(user.ID, workspaceID, actionID, page.PageSize, page.Offset)
		return result, page, total, actionError(err)
	}
}

func actionRevisions(actions actionApplication) pageOperation[models.ActionDefinitionRevisionSummary] {
	return func(r *http.Request) ([]models.ActionDefinitionRevisionSummary, Pagination, int, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return nil, Pagination{}, 0, err
		}
		page, err := ParsePage(r)
		if err != nil {
			return nil, Pagination{}, 0, err
		}
		result, total, err := actions.ListRevisions(user.ID, workspaceID, actionID, page.PageSize, page.Offset)
		return result, page, total, actionError(err)
	}
}

func actionRevision(actions actionApplication) readOperation[*models.ActionDefinitionRevision] {
	return func(r *http.Request) (*models.ActionDefinitionRevision, error) {
		user, workspaceID, actionID, err := actionTarget(r, true)
		if err != nil {
			return nil, err
		}
		revisionID, err := pathID(r, "revision_id")
		if err != nil {
			return nil, err
		}
		result, err := actions.GetRevision(user.ID, workspaceID, actionID, revisionID)
		return result, actionError(err)
	}
}

func actionTarget(r *http.Request, withAction bool) (user *models.User, workspaceID, actionID int, err error) {
	user, err = principal(r)
	if err != nil {
		return nil, 0, 0, err
	}
	workspaceID, err = pathID(r, "workspace_id")
	if err != nil {
		return nil, 0, 0, err
	}
	if !withAction {
		return user, workspaceID, 0, nil
	}
	actionID, err = pathID(r, "action_id")
	return user, workspaceID, actionID, err
}

func actionError(err error) error {
	if err == nil {
		return nil
	}
	var validation *services.ActionValidationError
	var invalidRequest *services.InvalidRequestError
	switch {
	case errors.Is(err, services.ErrActionNotVisible), errors.Is(err, repository.ErrNotFound):
		return newError(http.StatusNotFound, "not_found", "Action was not found")
	case errors.Is(err, services.ErrCodingAgentBindingRequired), errors.Is(err, services.ErrCodingAgentBindingInvalid):
		return newError(http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, services.ErrActionDisabled), errors.Is(err, services.ErrActionDefinitionInvalid), errors.As(err, &validation), errors.As(err, &invalidRequest):
		return newError(http.StatusBadRequest, "invalid_request", err.Error())
	default:
		return internalError(err)
	}
}
