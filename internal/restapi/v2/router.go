// Package v2 provides the canonical API v2 contract for session and bearer clients.
package v2

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	apispec "windshift/api"
	tokenauth "windshift/internal/auth"
	"windshift/internal/contextkeys"
	"windshift/internal/handlers"
	"windshift/internal/jiracsv"
	"windshift/internal/logger"
	"windshift/internal/models"
	"windshift/internal/objecttranslation"
	"windshift/internal/ratelimit"
	"windshift/internal/repository"
	"windshift/internal/services"
	"windshift/internal/services/actioncatalog"
	"windshift/internal/sla"
)

const (
	sessionPrefix = "/api/v2"
	restPrefix    = "/rest/api/v2"
)

//go:embed contract-metadata.json
var contractMetadataJSON []byte

// AuthClass states whether a route is public or needs a principal.
type AuthClass string

const (
	AuthPublic        AuthClass = "public"
	AuthAuthenticated AuthClass = "authenticated"
)

// Exposure states which authentication boundary publishes an operation.
type Exposure string

const (
	ExposureBoth    Exposure = "both"
	ExposureSession Exposure = "session"
	ExposureBearer  Exposure = "bearer"
)

// ResponseShape identifies the transport envelope used by an operation.
type ResponseShape string

const (
	ResponseRaw          ResponseShape = "raw"
	ResponseDirect       ResponseShape = "direct"
	ResponseDocument     ResponseShape = "document"
	ResponsePage         ResponseShape = "page"
	ResponseMetadata     ResponseShape = "metadata"
	ResponsePageMetadata ResponseShape = "page_metadata"
	ResponseEmpty        ResponseShape = "empty"
)

// AuditKind classifies how a mutating route reaches the audit log. Every
// mutating route must be classified; TestMutatingRoutesHaveAuditSpec enforces
// it against auditSpecRegistry.
type AuditKind string

const (
	// AuditUnspecified means the route is not classified. The coverage test
	// fails on it.
	AuditUnspecified AuditKind = ""
	// AuditRecorder means the handler records the event with logger.Record and
	// the request middleware flushes it.
	AuditRecorder AuditKind = "recorder"
	// AuditService means the application service emits the central audit event
	// with the request actor.
	AuditService AuditKind = "service"
	// AuditExempt means the mutation was reviewed and intentionally does not
	// write a central audit event; the registry comment records why.
	AuditExempt AuditKind = "exempt"
)

// Route describes one canonical operation and its authentication boundaries.
type Route struct {
	Method      string
	Path        string
	OperationID string
	Tag         string
	Summary     string
	Description string
	Auth        AuthClass
	Exposure    Exposure
	Scopes      []string
	// ScopesAny lists alternative token scopes: a bearer token satisfies the
	// route when it satisfies every scope in Scopes and at least one scope in
	// ScopesAny. Empty means Scopes is the whole requirement. It exists for
	// shared resources whose owning entity type is only known after the handler
	// resolves it (e.g. attachment binaries that may belong to an item or a page).
	ScopesAny           []string
	RequestType         reflect.Type
	RequestBodyOptional bool
	ResponseType        reflect.Type
	MetadataType        reflect.Type
	RequestMediaType    string
	ResponseMediaType   string
	SuccessStatus       int
	ResponseShape       ResponseShape
	Parameters          []ParameterMetadata
	DocumentedErrors    []int
	// Audit classifies how a mutating route reaches the audit log. It is set
	// from auditSpecRegistry for mutating methods and empty for reads.
	Audit AuditKind
}

// ParameterMetadata is the public contract for one operation parameter.
type ParameterMetadata struct {
	Name        string
	In          string
	Description string
	Required    bool
	Schema      map[string]any
}

type route struct {
	Route
	handler Handler
}

type routeBuilder struct {
	routes    []route
	transport transport
	exposure  Exposure
}

func (b *routeBuilder) metadata(method, path string, auth AuthClass, scopes []string) Route {
	return Route{
		Method:   method,
		Path:     path,
		Auth:     auth,
		Exposure: b.exposure,
		Scopes:   slices.Clone(scopes),
	}
}

func (b *routeBuilder) sessionOnly(register func()) {
	previous := b.exposure
	b.exposure = ExposureSession
	defer func() { b.exposure = previous }()
	register()
}

func (b *routeBuilder) SessionRead[Response any](path string, operation readOperation[Response]) {
	b.sessionOnly(func() {
		b.Read(path, AuthAuthenticated, nil, operation)
	})
}

func (b *routeBuilder) SessionPage[Response any](path string, operation pageOperation[Response]) {
	b.sessionOnly(func() {
		b.Page(path, AuthAuthenticated, nil, operation)
	})
}

func (b *routeBuilder) SessionJSON[Request, Response any](method, path string, status int, patch bool, operation jsonOperation[Request, Response]) {
	b.sessionOnly(func() {
		b.JSON(method, path, status, patch, AuthAuthenticated, nil, operation)
	})
}

func (b *routeBuilder) SessionCommand(method, path string, operation commandOperation) {
	b.sessionOnly(func() {
		b.Command(method, path, AuthAuthenticated, nil, operation)
	})
}

func (b *routeBuilder) Read[Response any](path string, auth AuthClass, scopes []string, operation readOperation[Response]) {
	metadata := b.metadata(http.MethodGet, path, auth, scopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = http.StatusOK
	metadata.ResponseShape = ResponseDocument
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.Read(http.StatusOK, operation),
	})
}

func (b *routeBuilder) Page[Response any](path string, auth AuthClass, scopes []string, operation pageOperation[Response]) {
	metadata := b.metadata(http.MethodGet, path, auth, scopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = http.StatusOK
	metadata.ResponseShape = ResponsePage
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.Page(operation),
	})
}

func (b *routeBuilder) PageMetadata[Response, Meta any](path string, auth AuthClass, scopes []string, operation pageMetadataOperation[Response, Meta]) {
	metadata := b.metadata(http.MethodGet, path, auth, scopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.MetadataType = reflect.TypeFor[Meta]()
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = http.StatusOK
	metadata.ResponseShape = ResponsePageMetadata
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.PageMetadata(operation),
	})
}

func (b *routeBuilder) Metadata[Response, Meta any](path string, auth AuthClass, scopes []string, operation metadataOperation[Response, Meta]) {
	metadata := b.metadata(http.MethodGet, path, auth, scopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.MetadataType = reflect.TypeFor[Meta]()
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = http.StatusOK
	metadata.ResponseShape = ResponseMetadata
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.Metadata(operation),
	})
}

func (b *routeBuilder) JSON[Request, Response any](method, path string, status int, patch bool, auth AuthClass, scopes []string, operation jsonOperation[Request, Response]) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.RequestType = reflect.TypeFor[Request]()
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.RequestMediaType = "application/json"
	if patch {
		metadata.RequestMediaType = "application/merge-patch+json"
	}
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = status
	metadata.ResponseShape = ResponseDocument
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.JSON(status, patch, operation),
	})
}

// RawResponse registers a handler that writes a direct response without the
// standard data envelope while retaining its public contract metadata.
func (b *routeBuilder) RawResponse[Response any](method, path string, status int, mediaType string, auth AuthClass, scopes []string, handler Handler) {
	b.rawResponse[Response](method, path, status, mediaType, auth, scopes, nil, handler)
}

// RawResponseAnyScope is RawResponse with an alternative scope set: a bearer
// token is admitted when it satisfies scopes or any single scope in anyScopes.
func (b *routeBuilder) RawResponseAnyScope[Response any](method, path string, status int, mediaType string, auth AuthClass, scopes, anyScopes []string, handler Handler) {
	b.rawResponse[Response](method, path, status, mediaType, auth, scopes, anyScopes, handler)
}

func (b *routeBuilder) rawResponse[Response any](method, path string, status int, mediaType string, auth AuthClass, scopes, anyScopes []string, handler Handler) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.ScopesAny = slices.Clone(anyScopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.ResponseMediaType = mediaType
	metadata.SuccessStatus = status
	metadata.ResponseShape = ResponseDirect
	b.routes = append(b.routes, route{Route: metadata, handler: handler})
}

// RawDocument registers a handler that parses a non-JSON request itself and
// writes the standard data envelope.
// RawHandler mounts a fully custom handler for non-JSON bodies (e.g. CSV
// streaming). ResponseMediaType declares the body the handler writes itself.
func (b *routeBuilder) RawHandler(method, path, responseMediaType string, status int, auth AuthClass, scopes []string, handler Handler) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.ResponseMediaType = responseMediaType
	metadata.SuccessStatus = status
	metadata.ResponseShape = ResponseRaw
	b.routes = append(b.routes, route{Route: metadata, handler: handler})
}

func (b *routeBuilder) RawDocument[Request, Response any](method, path string, status int, requestMediaType string, auth AuthClass, scopes []string, handler Handler) {
	b.rawDocument[Request, Response](method, path, status, requestMediaType, auth, scopes, false, handler)
}

// RawDocumentOptional is RawDocument with a documented but optional request
// body, for operations that must keep accepting bodyless legacy calls.
func (b *routeBuilder) RawDocumentOptional[Request, Response any](method, path string, status int, requestMediaType string, auth AuthClass, scopes []string, handler Handler) {
	b.rawDocument[Request, Response](method, path, status, requestMediaType, auth, scopes, true, handler)
}

func (b *routeBuilder) rawDocument[Request, Response any](method, path string, status int, requestMediaType string, auth AuthClass, scopes []string, optional bool, handler Handler) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.RequestType = reflect.TypeFor[Request]()
	metadata.RequestBodyOptional = optional
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.RequestMediaType = requestMediaType
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = status
	metadata.ResponseShape = ResponseDocument
	b.routes = append(b.routes, route{Route: metadata, handler: handler})
}

func (b *routeBuilder) Command(method, path string, auth AuthClass, scopes []string, operation commandOperation) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.SuccessStatus = http.StatusNoContent
	metadata.ResponseShape = ResponseEmpty
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.Command(operation),
	})
}

func (b *routeBuilder) Action[Response any](method, path string, status int, auth AuthClass, scopes []string, operation actionOperation[Response]) {
	metadata := b.metadata(method, path, auth, scopes)
	metadata.ResponseType = reflect.TypeFor[Response]()
	metadata.ResponseMediaType = "application/json"
	metadata.SuccessStatus = status
	metadata.ResponseShape = ResponseDocument
	b.routes = append(b.routes, route{
		Route:   metadata,
		handler: b.transport.Action(status, operation),
	})
}

type tokenAuthenticator interface {
	ValidateToken(string) (*models.User, *models.APIToken, error)
	CheckTokenPermissions(*models.APIToken, []string) bool
}

type csrfValidator interface {
	Allows(*http.Request) bool
}

type concurrencyLimiter interface {
	Acquire(int) (func(), bool)
}

// requestLimiter is the shared rate-limit engine. Satisfied by
// *ratelimit.Limiter. v2 uses Decide rather than Limit so the 429 keeps the
// v2 error envelope while still carrying the shared Retry-After and
// X-RateLimit-* headers.
type requestLimiter interface {
	Decide(*http.Request) (ratelimit.Result, bool)
}

type objectLocalizer interface {
	LocalizeResponse(context.Context, string, string, any) error
}

type labelApplication interface {
	Create(services.AuditActor, string, string) (*models.Label, error)
	Update(services.AuditActor, int, services.LabelUpdate) (*models.Label, error)
	Delete(services.AuditActor, int) error
	ListForItem(int) ([]models.Label, error)
	SetForItem(services.AuditActor, int, []int) ([]models.Label, error)
	AddToItem(services.AuditActor, int, int) ([]models.Label, error)
	RemoveFromItem(services.AuditActor, int, int) error
	BulkApply(services.AuditActor, services.BulkLabelOperation, func(int) (bool, error)) (services.BulkLabelResult, error)
}

type participantApplication interface {
	List(itemID int) ([]models.ItemParticipant, error)
	Add(ctx context.Context, actorID, itemID int, input services.ParticipantInput) ([]models.ItemParticipant, bool, error)
	Remove(ctx context.Context, actorID, itemID, customerID int) ([]models.ItemParticipant, error)
}

type itemReader interface {
	FindByID(int) (*models.Item, error)
	FindByIDsInWorkspace(ctx context.Context, workspaceID int, ids []int) ([]*models.Item, error)
}

type resourceAccess interface {
	CanViewWorkspace(int, int) (bool, error)
	CanEditWorkspace(int, int) (bool, error)
	CanAdminWorkspace(int, int) (bool, error)
	GetAccessibleWorkspaceIDs(int) ([]int, error)
}

type preferencesApplication interface {
	GetSnapshot(int) (services.UserPreferencesSnapshot, error)
	UpdateSnapshot(int, services.UserPreferencesPatch) (services.UserPreferencesSnapshot, error)
}

type recurrenceApplication interface {
	Get(int) (*models.RecurrenceRule, error)
	Create(int, int, int, models.CreateRecurrenceRequest, ...services.AuditActor) (*models.RecurrenceRule, error)
	UpdateWithPatch(int, services.RecurrenceUpdate, ...services.AuditActor) (*models.RecurrenceRule, error)
	Delete(int, ...services.AuditActor) error
	ListInstances(int, int, int) (*services.RecurrenceInstances, error)
	ForceGenerate(int, ...services.AuditActor) (int, error)
	ListByWorkspace(int) ([]*models.RecurrenceRule, error)
	Preview(models.RRulePreviewRequest) (*services.RecurrencePreview, error)
}

type itemDiagramApplication interface {
	List(int) ([]models.ItemDiagram, error)
	Get(int) (*models.ItemDiagram, error)
	Create(int, string, string, int) (*models.ItemDiagram, error)
	Patch(int, *string, *string, int) (*models.ItemDiagram, error)
	Delete(int, int) (*models.ItemDiagram, error)
}

type pageReader interface {
	GetByID(int) (*models.Page, error)
}

type pageApplication interface {
	List(int, int) ([]models.Page, error)
	ListTitlesAcrossWorkspaces(int, []int) ([]services.PageTitleRow, error)
	ListSummariesAcrossWorkspaces(int, []int, string, int) ([]services.PageSummaryRow, error)
	EffectiveLevels(int, int) (map[int]string, error)
	Get(int, int, int) (*models.Page, error)
	Search(int, int, string, int) ([]models.Page, error)
	ListArchived(int, int) ([]repository.ArchivedPageRow, error)
	ListHistory(int, int, int, int, int) ([]models.PageRevision, int, error)
	GetRevision(int, int, int, int) (*models.PageRevision, error)
	GetPermissions(int, int, int) (services.PagePermissionsResult, error)
	Create(services.AuditActor, services.CreatePageInput) (*models.Page, error)
	Update(services.AuditActor, int, services.PageApplicationUpdateInput) (*models.Page, error)
	Move(services.AuditActor, int, int, *int, *int, *int, *int) (*models.Page, error)
	Archive(services.AuditActor, int, int) (*models.Page, error)
	Restore(services.AuditActor, int, int, int) (*models.Page, error)
	GrantPermission(services.AuditActor, int, int, string, int, string) (*models.PagePermission, error)
	RevokePermission(services.AuditActor, int, int, int) error
	SetInheritance(services.AuditActor, int, int, bool) (*models.Page, error)
	Unarchive(services.AuditActor, int, int) (*models.Page, error)
}

type pageDiagramApplication interface {
	Create(context.Context, services.AuditActor, services.CreatePageDiagramInput) (*services.PageDiagram, error)
	List(context.Context, services.AuditActor, int) ([]services.PageDiagram, error)
	Get(context.Context, services.AuditActor, int, int) (*services.PageDiagram, error)
	Update(context.Context, services.AuditActor, services.UpdatePageDiagramInput) (*services.PageDiagram, error)
}

type pageAccess interface {
	HasWorkspacePermissionFor(int, int, string) (bool, error)
	Can(int, int, int, string) (bool, error)
}

type pageLabelApplication interface {
	List(int) ([]models.PageLabel, error)
	Get(int, int) (*models.PageLabel, error)
	Create(int, string, string, ...services.AuditActor) (*models.PageLabel, error)
	Update(int, int, services.PageLabelUpdate, ...services.AuditActor) (*models.PageLabel, error)
	Delete(int, int, ...services.AuditActor) (*models.PageLabel, error)
	ListForPage(int) ([]models.PageLabel, error)
	SetForPage(int, int, []int) ([]models.PageLabel, error)
	AddToPage(int, int, int) ([]models.PageLabel, error)
	RemoveFromPage(int, int) error
}

type cannedResponseApplication interface {
	List(workspaceID int, includeArchived bool) ([]models.CannedResponse, error)
	Get(workspaceID, id int) (*models.CannedResponse, error)
	Create(workspaceID int, input services.CannedResponseInput, actors ...services.AuditActor) (*models.CannedResponse, error)
	Update(workspaceID, id int, update services.CannedResponseUpdate, actors ...services.AuditActor) (*models.CannedResponse, error)
	Delete(workspaceID, id int, actors ...services.AuditActor) (*models.CannedResponse, error)
	RenderPreview(workspaceID, id, itemID int, actors ...services.AuditActor) (string, error)
}

type worklogApplication interface {
	Create(int, services.WorklogMutationInput) (*services.WorklogMutationResult, error)
	Update(int, int, services.WorklogMutationInput) (*services.WorklogMutationResult, error)
	Delete(int) error
	Get(int) (*models.Worklog, error)
	ListMine(repository.WorklogListFilter) ([]models.Worklog, int, error)
	List(repository.WorklogDetailFilter) ([]models.Worklog, error)
	ListPage(repository.WorklogDetailFilter) ([]models.Worklog, int, error)
	Aggregate(ctx context.Context, filter repository.WorklogDetailFilter, timezone string) (*services.WorklogAggregate, error)
}

type timeAccess interface {
	CanBookTimeOnProject(int, int) (bool, error)
	CanEditWorklog(int, int) (bool, error)
	CanViewWorklog(int, int) (bool, error)
	CanViewProject(int, int) (bool, error)
	AccessibleTimeProjectIDs(int) ([]int, error)
	GetAccessibleProjects(int) ([]int, error)
	GetManagedProjects(int) ([]int, error)
	IsTimeProjectManager(int, int) (bool, error)
}

type systemAdministrator interface {
	IsSystemAdmin(int) (bool, error)
}

type globalPermissionReader interface {
	HasGlobalPermission(int, string) (bool, error)
}

type teamAccess interface {
	IsTeamAdmin(teamID, userID int) (bool, error)
}

type groupApplication interface {
	ListPage(int, int) ([]models.TeamGroup, int, error)
	Get(int, bool) (*models.TeamGroup, error)
	Create(string, string, int) (*services.GroupMutationResult, error)
	Update(int, services.GroupUpdateInput) (*services.GroupMutationResult, error)
	Delete(int) (*repository.GroupDeleteSnapshot, error)
}

type adminUserApplication interface {
	ListAdmin(services.PaginationParams) ([]models.User, int, error)
	GetByID(int) (*models.User, error)
	GetGroupIDs(int) ([]int, error)
	UpdateAdmin(int, services.AdminUserUpdate) (*services.AdminUserUpdateResult, error)
}

type commentApplication interface {
	Get(int) (*services.CommentWithDetails, error)
	GetFeedByItemID(int, bool, services.CommentFeedOptions) (*services.CommentFeedPage, error)
	GetFeedByItemIDs([]int, bool, services.CommentFeedOptions) (map[int]*services.CommentFeedPage, error)
	CountFeedByItemID(int) (int, error)
	UserCanReadItemAsApprover(context.Context, int, int) (bool, error)
	Create(services.CreateCommentParams) (*services.CreateCommentResult, error)
	CreateContext(context.Context, services.CreateCommentParams) (*services.CreateCommentResult, error)
	UpdateWithEffects(services.UpdateCommentParams) (*models.Comment, error)
	DeleteWithEffects(services.DeleteCommentParams) error
	AttachReactions([]models.Comment) error
	AddReaction(commentID, userID int, reaction string) ([]models.CommentReaction, error)
	RemoveReaction(commentID, userID int, reaction string) error
}

type commentAccess interface {
	HasWorkspacePermission(int, int, string) (bool, error)
	HasGlobalPermission(int, string) (bool, error)
}

type attachmentApplication interface {
	UploadPolicy() (services.ItemAttachmentUploadPolicy, error)
	ListItemAttachments(int, int, int, int) ([]models.Attachment, int, error)
	GetItemAttachment(int, int) (*models.Attachment, error)
	OpenItemAttachment(context.Context, int, int, bool) (*services.ItemAttachmentBinary, error)
	UploadItemAttachment(context.Context, services.ItemAttachmentUploadInput) (models.AttachmentUploadResponse, error)
	SetItemAttachmentInternal(int, int, bool) (*models.Attachment, error)
	DeleteItemAttachment(context.Context, int, int) error
}

type pageAttachmentApplication interface {
	UploadPolicy() (services.ItemAttachmentUploadPolicy, error)
	UploadPageAttachment(context.Context, services.PageAttachmentUploadInput) (models.AttachmentUploadResponse, error)
	OpenPageAttachment(context.Context, int, int, bool) (*services.ItemAttachmentBinary, error)
}

type collectionApplication interface {
	List(services.CollectionListParams) ([]models.Collection, int, error)
	Get(int, int) (*models.Collection, error)
	GetBySlug(int, string) (*models.Collection, error)
	Create(services.AuditActor, models.Collection) (*models.Collection, error)
	Update(services.AuditActor, int, services.CollectionUpdate) (*models.Collection, error)
	UpdateSharing(services.AuditActor, int, services.CollectionSharingUpdate) (*models.Collection, error)
	Delete(services.AuditActor, int) error
	ListCategories() ([]models.CollectionCategory, error)
	GetCategory(int) (*models.CollectionCategory, error)
	CreateCategory(services.AuditActor, models.CollectionCategory) (*models.CollectionCategory, error)
	PatchCategory(services.AuditActor, int, services.CollectionCategoryPatch) (*models.CollectionCategory, error)
	DeleteCategory(services.AuditActor, int) error
	GetBoardConfiguration(int, services.BoardConfigurationScope) (*models.BoardConfiguration, error)
	GetBoardConfigurationBootstrap(context.Context, int, services.BoardConfigurationScope, *int) (*services.BoardConfigurationBootstrap, error)
	PutBoardConfiguration(services.AuditActor, services.BoardConfigurationScope, models.BoardConfigurationRequest) (*models.BoardConfiguration, error)
	PatchBoardConfiguration(services.AuditActor, services.BoardConfigurationScope, services.BoardConfigurationPatch) (*models.BoardConfiguration, error)
	DeleteBoardConfiguration(services.AuditActor, services.BoardConfigurationScope) error
}

type planningApplication interface {
	ListMilestones(int, services.MilestoneListParams) ([]services.MilestoneResult, int, error)
	GetMilestone(int, int) (*services.MilestoneResult, error)
	CreateMilestone(int, services.AuditActor, services.CreateMilestoneParams) (*services.MilestoneResult, error)
	UpdateMilestone(int, services.AuditActor, services.UpdateMilestoneParams) (*services.MilestoneResult, error)
	DeleteMilestone(int, services.AuditActor, int) error
	ReorderMilestones(int, services.AuditActor, services.MilestoneScope, []int) error
	GetMilestoneProgress(int, int) (*services.MilestoneProgressReport, error)
	GetMilestoneTestStatistics(int, int) (*services.MilestoneTestStats, error)
	GetMilestoneTestStatisticsBatch(int, []int) (map[int]*services.MilestoneTestStats, error)
	ReleaseMilestone(context.Context, int, services.AuditActor, int, services.ReleaseMilestoneInput) (*services.MilestoneResult, error)
	ListIterations(int, services.IterationListParams) ([]services.IterationResult, int, error)
	GetIteration(int, int) (*services.IterationResult, error)
	CreateIteration(int, services.AuditActor, services.CreateIterationParams) (*services.IterationResult, error)
	UpdateIteration(int, services.AuditActor, services.UpdateIterationParams) (*services.IterationResult, error)
	DeleteIteration(int, services.AuditActor, int) error
	CompleteIteration(context.Context, int, int, *int) (*services.CompleteIterationResult, error)
	GetIterationProgress(int, int) (*services.IterationProgressReport, error)
	GetIterationBurndown(int, int) (*services.IterationBurndownData, error)
	GetIterationProgressBatch(int, []int) (map[int]*services.IterationProgressReport, error)
}

type milestoneCommentApplication interface {
	GetFeed(userID, milestoneID int, options services.CommentFeedOptions) (*services.MilestoneCommentFeedPage, error)
	CountFeed(milestoneID int) (int, error)
	Create(userID, milestoneID int, content string) (*models.MilestoneComment, error)
	Update(userID, milestoneID, commentID int, content string) (*models.MilestoneComment, error)
	Delete(userID, milestoneID, commentID int) error
}

type milestonePageLinkApplication interface {
	List(userID, milestoneID int) ([]models.MilestonePageLink, error)
	Create(userID, milestoneID, pageID int) (*models.MilestonePageLink, error)
	Delete(userID, milestoneID, linkID int) error
}

type milestoneActivityApplication interface {
	List(userID, milestoneID int, params services.MilestoneActivityListParams) ([]models.MilestoneActivity, bool, error)
}

type linkApplication interface {
	ListLinkTypes(bool) ([]models.LinkType, error)
	ListLinksForEntityWithChecks(int, string, int) ([]models.ItemLink, []models.ItemLink, error)
	ListBatch(context.Context, int, services.BatchLinkParams) ([]services.BatchItemLinks, int, error)
	CreateManagedLink(int, services.CreateItemLinkParams) (*models.ItemLink, error)
	DeleteLinkWithChecks(int, int) error
	SearchLinkable(int, string, string, int, []int) ([]models.LinkableItem, error)
	ListFieldLinks(int, int, int) ([]models.ItemLink, error)
}

type agentRunApplication interface {
	ListForWorkspace(context.Context, int, int, int, int) ([]*models.AgentRun, error)
	ListForItem(context.Context, int, int, int, int) ([]*models.AgentRun, error)
	Get(context.Context, int, int) (*models.AgentRun, error)
	Usage(context.Context, int, int) (repository.RunUsageTotals, error)
	Events(context.Context, int, int, int, int) ([]*models.AgentRunEvent, error)
	Rerun(context.Context, int, int) (bool, error)
	Cancel(context.Context, int, int, bool) (services.AgentRunCancelResult, error)
}

type actionApplication interface {
	ListTemplates() []services.ActionTemplateSummary
	ApplyTemplate(context.Context, int, int, services.AuditActor, string, int) (*services.ApplyToWorkspaceResult, error)
	Catalog(int, int) (services.ActionCatalog, error)
	Validate(int, int, models.CreateActionRequest) (actioncatalog.ValidationErrors, error)
	List(int, int) ([]*models.Action, error)
	Get(int, int, int) (*models.Action, error)
	Create(int, int, services.AuditActor, models.CreateActionRequest) (*models.Action, error)
	Update(int, int, int, services.AuditActor, models.UpdateActionRequest) (*models.Action, error)
	Delete(int, int, int, services.AuditActor) error
	Logs(int, int, int, int, int) ([]*models.ActionExecutionLog, int, error)
	ListRevisions(int, int, int, int, int) ([]models.ActionDefinitionRevisionSummary, int, error)
	GetRevision(int, int, int, int) (*models.ActionDefinitionRevision, error)
	Execute(int, int, int, int) (models.ActionExecutionStatus, error)
}

// proxyTrustDiagnostics is the admin proxy-trust read the v2 session route
// exposes. *handlers.DiagnosticsHandler satisfies it.
type proxyTrustDiagnostics interface {
	ProxyTrust(r *http.Request) (handlers.ProxyTrustStatus, error)
}

// Deps lists every required v2 dependency. Construction has no fallbacks.
type Deps struct {
	OperatorControls             *services.OperatorControlsService
	PasskeyLogin                 passkeyLoginHTTP
	PasskeyLoginLimiter          requestLimiter
	CustomerAccess               customerAccessHTTP
	Mux                          *http.ServeMux
	Tokens                       tokenAuthenticator
	Users                        userReader
	Statuses                     statusReader
	Teams                        teamReader
	Workflows                    workflowReader
	Configuration                configurationReader
	ObjectTranslations           objectLocalizer
	Catalog                      catalogReader
	CatalogMutations             catalogMutationApplication
	CustomFieldProvisioning      *services.CustomFieldProvisioningService
	Screens                      *services.ScreenProvisioningService
	WorkspaceRoles               *services.WorkspaceRoleProvisioningService
	ConfigurationSetProvisioning *services.ConfigurationSetProvisioningService
	ConfigSetConformance         *services.ConfigSetConformanceService
	WorkspaceBundleExport        *services.WorkspaceBundleExportService
	WorkspaceBundleImport        *services.WorkspaceBundleImportService
	PackApply                    *services.PackApplyService
	ConfigurationSetExport       *services.ConfigSetExportService
	StoryPointRollup             storyPointRollupReader
	HierarchyLevels              *services.EnumService
	Workspaces                   workspaceApplication
	ItemTemplates                itemTemplateApplication
	Labels                       labelApplication
	Participants                 participantApplication
	Items                        itemReader
	Access                       resourceAccess
	Preferences                  preferencesApplication
	Recurrence                   recurrenceApplication
	ItemDiagrams                 itemDiagramApplication
	Pages                        pageReader
	PageApplication              pageApplication
	PageDiagrams                 pageDiagramApplication
	PageAccess                   pageAccess
	PageLabels                   pageLabelApplication
	CannedResponses              cannedResponseApplication
	PagePublication              *services.KnowledgePublicationService
	Worklogs                     worklogApplication
	TimeAccess                   timeAccess
	TimeProjects                 timeProjectApplication
	Timers                       timerApplication
	SystemAdmins                 systemAdministrator
	GlobalPermission             globalPermissionReader
	// TeamAccess checks team-level membership roles. Optional: nil keeps the
	// team-scoped routes answering not-found.
	TeamAccess         teamAccess
	Groups             groupApplication
	AdminUsers         adminUserApplication
	AuditLogs          auditLogReader
	AdminTokens        adminTokenManager
	AdminAuditor       *logger.Auditor
	AdminTranslations  *objecttranslation.Service
	Comments           commentApplication
	CommentAccess      commentAccess
	Attachments        attachmentApplication
	PageAttachments    pageAttachmentApplication
	Collections        collectionApplication
	Planning           planningApplication
	MilestoneComments  milestoneCommentApplication
	MilestonePageLinks milestonePageLinkApplication
	MilestoneActivity  milestoneActivityApplication
	Links              linkApplication
	SCMItemLinks       scmItemLinkApplication
	AgentRuns          agentRunApplication
	AgentSkills        agentSkillReader
	ConditionSets      conditionSetApplication
	Governance         governanceApplication
	Actions            actionApplication
	TestManagement     *services.TestManagementApplicationService
	Assets             *services.AssetApplicationService
	ItemApplication    *services.ItemApplicationService
	ItemDetail         *services.ItemDetailApplicationService
	ItemLifecycle      *services.ItemLifecycleService
	TicketImport       *services.TicketImportService
	JiraCSV            *jiracsv.Service
	// Diagnostics serves the admin proxy-trust read on the session contract.
	Diagnostics       proxyTrustDiagnostics
	SessionMiddleware func(http.Handler) http.Handler
	SearchAllowed     func(*http.Request) bool
	DBRequestTimeout  time.Duration
	CORS              Middleware
	CSRF              csrfValidator
	Concurrency       concurrencyLimiter
	// RateLimiter is the per-user request-rate backstop for authenticated v2
	// routes. Optional: nil leaves v2 unthrottled.
	RateLimiter requestLimiter
	// SLA serves the read-only item SLA state and compliance report. Optional:
	// nil keeps the routes registered but answering not-found.
	SLA *sla.Engine
	// SLACalendars serves workspace working-calendar configuration. Optional:
	// nil keeps the routes registered but answering not-found.
	SLACalendars *services.SLACalendarService
	// SLASettings serves SLA warning-threshold configuration. Optional: nil
	// keeps the routes registered but answering not-found.
	SLASettings *services.SLASettingsService
	// SLATeamBindings serves team-workspace consent bindings. Optional: nil
	// keeps the routes registered but answering not-found.
	SLATeamBindings *services.SLATeamBindingService
	// SLAMetrics serves SLA metric configuration. Optional: nil keeps the
	// routes registered but answering not-found.
	SLAMetrics *services.SLAMetricService
}

// RegisterRoutes validates dependencies and mounts the canonical inventory twice.
func RegisterRoutes(deps Deps) error {
	if deps.Mux == nil {
		return errors.New("v2: Mux is required")
	}
	if deps.Tokens == nil {
		return errors.New("v2: Tokens is required")
	}
	if deps.Users == nil {
		return errors.New("v2: Users is required")
	}
	if deps.Statuses == nil {
		return errors.New("v2: Statuses is required")
	}
	if deps.Workflows == nil {
		return errors.New("v2: Workflows is required")
	}
	if deps.Configuration == nil {
		return errors.New("v2: Configuration is required")
	}
	if deps.Catalog == nil {
		return errors.New("v2: Catalog is required")
	}
	if deps.CatalogMutations == nil {
		return errors.New("v2: CatalogMutations is required")
	}
	if deps.Workspaces == nil {
		return errors.New("v2: Workspaces is required")
	}
	if deps.ItemTemplates == nil {
		return errors.New("v2: ItemTemplates is required")
	}
	if deps.Labels == nil {
		return errors.New("v2: Labels is required")
	}
	if deps.Participants == nil {
		return errors.New("v2: Participants is required")
	}
	if deps.Items == nil {
		return errors.New("v2: Items is required")
	}
	if deps.Access == nil {
		return errors.New("v2: Access is required")
	}
	if deps.Preferences == nil {
		return errors.New("v2: Preferences is required")
	}
	if deps.Recurrence == nil {
		return errors.New("v2: Recurrence is required")
	}
	if deps.ItemDiagrams == nil {
		return errors.New("v2: ItemDiagrams is required")
	}
	if deps.Pages == nil {
		return errors.New("v2: Pages is required")
	}
	if deps.PageApplication == nil {
		return errors.New("v2: PageApplication is required")
	}
	if deps.PageDiagrams == nil {
		return errors.New("v2: PageDiagrams is required")
	}
	if deps.PageAccess == nil {
		return errors.New("v2: PageAccess is required")
	}
	if deps.PageLabels == nil {
		return errors.New("v2: PageLabels is required")
	}
	if deps.CannedResponses == nil {
		return errors.New("v2: CannedResponses is required")
	}
	if deps.PagePublication == nil {
		return errors.New("v2: PagePublication is required")
	}
	if deps.Worklogs == nil {
		return errors.New("v2: Worklogs is required")
	}
	if deps.TimeAccess == nil {
		return errors.New("v2: TimeAccess is required")
	}
	if deps.TimeProjects == nil {
		return errors.New("v2: TimeProjects is required")
	}
	if deps.Timers == nil {
		return errors.New("v2: Timers is required")
	}
	if deps.SystemAdmins == nil {
		return errors.New("v2: SystemAdmins is required")
	}
	if deps.Groups == nil {
		return errors.New("v2: Groups is required")
	}
	if deps.AdminUsers == nil {
		return errors.New("v2: AdminUsers is required")
	}
	if deps.AuditLogs == nil {
		return errors.New("v2: AuditLogs is required")
	}
	if deps.AdminTokens == nil {
		return errors.New("v2: AdminTokens is required")
	}
	if deps.AdminAuditor == nil {
		return errors.New("v2: AdminAuditor is required")
	}
	if deps.AdminTranslations == nil {
		return errors.New("v2: AdminTranslations is required")
	}
	if deps.Comments == nil {
		return errors.New("v2: Comments is required")
	}
	if deps.CommentAccess == nil {
		return errors.New("v2: CommentAccess is required")
	}
	if deps.Attachments == nil {
		return errors.New("v2: Attachments is required")
	}
	if deps.PageAttachments == nil {
		return errors.New("v2: PageAttachments is required")
	}
	if deps.Collections == nil {
		return errors.New("v2: Collections is required")
	}
	if deps.Planning == nil {
		return errors.New("v2: Planning is required")
	}
	if deps.MilestoneComments == nil {
		return errors.New("v2: MilestoneComments is required")
	}
	if deps.MilestonePageLinks == nil {
		return errors.New("v2: MilestonePageLinks is required")
	}
	if deps.MilestoneActivity == nil {
		return errors.New("v2: MilestoneActivity is required")
	}
	if deps.Links == nil {
		return errors.New("v2: Links is required")
	}
	if deps.SCMItemLinks == nil {
		return errors.New("v2: SCMItemLinks is required")
	}
	if deps.AgentRuns == nil {
		return errors.New("v2: AgentRuns is required")
	}
	if deps.AgentSkills == nil {
		return errors.New("v2: AgentSkills is required")
	}
	if deps.ConditionSets == nil {
		return errors.New("v2: ConditionSets is required")
	}
	if deps.Governance == nil {
		return errors.New("v2: Governance is required")
	}
	if deps.Actions == nil {
		return errors.New("v2: Actions is required")
	}
	if deps.TestManagement == nil {
		return errors.New("v2: TestManagement is required")
	}
	if deps.Assets == nil {
		return errors.New("v2: Assets is required")
	}
	if deps.ItemApplication == nil {
		return errors.New("v2: ItemApplication is required")
	}
	if deps.ItemDetail == nil {
		return errors.New("v2: ItemDetail is required")
	}
	if deps.SessionMiddleware == nil {
		return errors.New("v2: SessionMiddleware is required")
	}
	if deps.Concurrency == nil {
		return errors.New("v2: Concurrency is required")
	}
	if deps.CORS == nil {
		return errors.New("v2: CORS is required")
	}

	routes := buildRoutes(deps)
	if err := validateRouteScopes(routes); err != nil {
		return err
	}
	registerMount(deps.Mux, sessionPrefix, routes, deps, true)
	registerMount(deps.Mux, restPrefix, routes, deps, false)
	return nil
}

// Inventory returns a copy of the canonical route metadata.
func Inventory() []Route {
	routes := buildRoutes(Deps{})
	inventory := make([]Route, len(routes))
	for i, item := range routes {
		inventory[i] = item.Route
		inventory[i].Scopes = slices.Clone(item.Scopes)
		inventory[i].ScopesAny = slices.Clone(item.ScopesAny)
	}
	return inventory
}

// BearerInventory returns the operations published by the public REST API.
func BearerInventory() []Route {
	inventory := Inventory()
	result := make([]Route, 0, len(inventory))
	for _, item := range inventory {
		if item.Exposure == ExposureBoth || item.Exposure == ExposureBearer {
			result = append(result, item)
		}
	}
	return result
}

func buildRoutes(deps Deps) []route {
	builder := routeBuilder{exposure: ExposureBoth}
	builder.RawResponse[map[string]any](http.MethodGet, "/openapi.json", http.StatusOK, "application/json", AuthPublic, nil, serveOpenAPI(apispec.V2SpecJSON))
	builder.Read("/users/me", AuthAuthenticated, []string{"users:read"}, getCurrentUser(deps.Users))
	registerCatalogRoutes(&builder, deps)
	registerCustomFieldMutationRoutes(&builder, deps)
	registerScreenRoutes(&builder, deps)
	registerWorkspaceRoleRoutes(&builder, deps)
	registerConfigurationSetRoutes(&builder, deps)
	registerWorkspaceBundleRoutes(&builder, deps)
	registerPackRoutes(&builder, deps)
	registerHierarchyLevelRoutes(&builder, deps)
	registerScopedCatalogRoutes(&builder, deps.Catalog, deps.Workspaces, deps.ItemTemplates, deps.ObjectTranslations)
	registerLabelRoutes(&builder, deps)
	registerItemParticipantRoutes(&builder, deps)
	registerPreferenceRoutes(&builder, deps.Preferences)
	registerRecurrenceRoutes(&builder, deps)
	registerItemDiagramRoutes(&builder, deps)
	registerPageDiagramRoutes(&builder, deps)
	registerPageLabelRoutes(&builder, deps)
	registerCannedResponseRoutes(&builder, deps)
	registerWorklogRoutes(&builder, deps)
	registerTimeRoutes(&builder, deps)
	registerAdminRoutes(&builder, deps)
	registerOperatorControlsRoutes(&builder, deps)
	registerAdminIntegrationRoutes(&builder, deps)
	registerPageRoutes(&builder, deps)
	registerCommentRoutes(&builder, deps)
	registerAttachmentRoutes(&builder, deps)
	registerCollectionRoutes(&builder, deps.Collections)
	registerBoardPublicationRoutes(&builder, deps.Collections)
	registerBoardPlacementRoutes(&builder, deps.Collections)
	registerPortalBoardRoutes(&builder, deps)
	registerCustomerAccessRoutes(&builder, deps)
	registerPasskeyLoginRoutes(&builder, deps)
	registerPlanningRoutes(&builder, deps.Planning)
	registerMilestoneCommentRoutes(&builder, deps)
	registerMilestonePageLinkRoutes(&builder, deps)
	registerMilestoneActivityRoutes(&builder, deps)
	registerLinkRoutes(&builder, deps.Links, deps.CatalogMutations, deps.ObjectTranslations)
	registerSCMLinkRoutes(&builder, deps.SCMItemLinks)
	registerAgentRunRoutes(&builder, deps.AgentRuns)
	registerAgentSkillRoutes(&builder, deps.AgentSkills)
	registerGovernanceRoutes(&builder, deps.ConditionSets, deps.Governance)
	registerActionRoutes(&builder, deps.Actions)
	registerTestManagementRoutes(&builder, deps.TestManagement)
	registerAssetRoutes(&builder, deps.Assets)
	registerItemRoutes(&builder, deps.ItemApplication, deps.ItemDetail, deps.ItemLifecycle, deps.Access, deps.StoryPointRollup, deps.DBRequestTimeout, deps.ObjectTranslations)
	registerQueueRoutes(&builder, deps.ItemApplication)
	registerSupportMetricsRoutes(&builder, deps)
	registerOverviewChartRoutes(&builder, deps)
	registerSLARoutes(&builder, deps)
	registerSLACalendarRoutes(&builder, deps)
	registerSLATeamCalendarRoutes(&builder, deps)
	registerSLAWarningThresholdRoutes(&builder, deps)
	registerSLATeamBindingRoutes(&builder, deps)
	registerSLAMetricRoutes(&builder, deps)
	registerTicketImportRoutes(&builder, deps.TicketImport)
	registerJiraCSVRoutes(&builder, deps)
	applyEmbeddedContractMetadata(builder.routes, contractMetadataJSON)
	applyAuditSpecs(builder.routes)
	return builder.routes
}

// applyAuditSpecs classifies every mutating route from auditSpecRegistry. A
// route absent from the registry keeps AuditUnspecified so the coverage test
// fails until it is reviewed and classified.
func applyAuditSpecs(routes []route) {
	for index := range routes {
		if isSafeMethod(routes[index].Method) {
			continue
		}
		routes[index].Audit = auditSpecRegistry[routes[index].OperationID]
	}
}

func applyEmbeddedContractMetadata(routes []route, document []byte) {
	var spec struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Parameters map[string]ParameterMetadata `json:"parameters"`
		} `json:"components"`
	}
	if json.Unmarshal(document, &spec) != nil {
		return
	}
	for index := range routes {
		item := spec.Paths[routes[index].Path]
		var operation struct {
			Tag         []string                   `json:"tags"`
			Summary     string                     `json:"summary"`
			Description string                     `json:"description"`
			Parameters  []json.RawMessage          `json:"parameters"`
			Responses   map[string]json.RawMessage `json:"responses"`
		}
		raw := item[strings.ToLower(routes[index].Method)]
		_ = json.Unmarshal(raw, &operation)
		routes[index].OperationID = canonicalOperationID(routes[index].Method, routes[index].Path)
		if routes[index].Summary == "" {
			if len(operation.Tag) > 0 {
				routes[index].Tag = operation.Tag[0]
			}
			routes[index].Summary = operation.Summary
			routes[index].Description = semanticRouteDescription(routes[index].Method, operation.Summary)
		}
		routes[index].Parameters = contractParameters(item["parameters"], operation.Parameters, spec.Components.Parameters)
		if routes[index].Path == "/workspaces/{workspace_id}/actions/validate" && routes[index].Tag == "" {
			routes[index].Tag = "Automation"
			routes[index].Summary = "Validate action"
			routes[index].Description = "Dry-run validation for an action definition."
		}
		for status := range operation.Responses {
			code, err := strconv.Atoi(status)
			if err == nil && code >= 400 {
				routes[index].DocumentedErrors = append(routes[index].DocumentedErrors, code)
			}
		}
		sharedErrors := []int{http.StatusInternalServerError}
		if routes[index].Auth == AuthAuthenticated {
			sharedErrors = append(sharedErrors, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests)
		}
		if routes[index].RequestType != nil {
			sharedErrors = append(sharedErrors, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType)
		}
		if strings.Contains(routes[index].Path, "{") {
			sharedErrors = append(sharedErrors, http.StatusNotFound)
		}
		for _, code := range sharedErrors {
			if !slices.Contains(routes[index].DocumentedErrors, code) {
				routes[index].DocumentedErrors = append(routes[index].DocumentedErrors, code)
			}
		}
		slices.Sort(routes[index].DocumentedErrors)
		applyParameterCorrections(&routes[index].Route)
		applyBoardContractMetadata(&routes[index].Route)
	}
}

func contractParameters(pathRaw json.RawMessage, operationRaw []json.RawMessage, components map[string]ParameterMetadata) []ParameterMetadata {
	var pathParameters []json.RawMessage
	_ = json.Unmarshal(pathRaw, &pathParameters)
	result := make([]ParameterMetadata, 0, len(pathParameters)+len(operationRaw))
	for _, raw := range append(pathParameters, operationRaw...) {
		var reference struct {
			Ref string `json:"$ref"`
		}
		_ = json.Unmarshal(raw, &reference)
		if strings.HasPrefix(reference.Ref, "#/components/parameters/") {
			result = appendUniqueParameter(result, components[strings.TrimPrefix(reference.Ref, "#/components/parameters/")])
			continue
		}
		var parameter ParameterMetadata
		if json.Unmarshal(raw, &parameter) == nil && parameter.Name != "" {
			result = appendUniqueParameter(result, parameter)
		}
	}
	return result
}

func appendUniqueParameter(parameters []ParameterMetadata, candidate ParameterMetadata) []ParameterMetadata {
	for _, parameter := range parameters {
		if parameter.Name == candidate.Name && parameter.In == candidate.In {
			return parameters
		}
	}
	return append(parameters, candidate)
}

func applyParameterCorrections(route *Route) {
	if strings.HasPrefix(route.Path, jiraCSVBase+"/") {
		switch route.Path {
		case jiraCSVBase + "/key":
			upsertParameter(route, stringQuery("key", "Proposed new workspace key."))
		case jiraCSVBase + "/catalog":
			upsertParameter(route, positiveIDQuery("workspace_id", "Existing destination; omit for workspace creation defaults."))
		case jiraCSVBase + "/jobs/{job_id}":
			upsertParameter(route, ParameterMetadata{Name: "job_id", In: "path", Required: true, Description: "Owned CSV import job identifier.", Schema: map[string]any{"type": "string"}})
		case jiraCSVBase + "/start":
			route.DocumentedErrors = append(route.DocumentedErrors, http.StatusConflict)
		}
	}
	if route.Path == "/operator-controls" {
		route.Description = "Read effective operator restrictions, current instance usage and blocked script definitions. Requires system administrator permission and admin:operator-controls:read for bearer tokens. Credentials and deployment paths are never returned. This read-only operation cannot modify operator policy."
	}
	if route.Path == "/admin/diagnostics/proxy-trust" {
		route.Tag = "Administration"
		route.Summary = "Read proxy trust diagnostics"
		route.Description = "Reports the resolved client-IP trust mode, the effective proxy allowlist and ignored entries, and the bounded process-local peer observations for this replica. Peer observations never authorize trust: confirm an address is a reverse proxy before adding it to ADDITIONAL_PROXIES. Requires system administrator permission and admin:operator-controls:read for bearer tokens; the runtime-diagnostics operator control may also deny the read."
	} else if strings.HasPrefix(route.Path, "/admin/") && route.Exposure == ExposureBoth {
		route.Description += " Requires system administrator permission and the declared bearer token scope. Responses use the standard v2 envelope."
		if route.Path == "/admin/audit-logs/since" {
			route.Description = "Requires system administrator permission and admin:audit-logs:read. Returns entries with ID greater than after_id in ascending order inside the v2 data envelope. Persist next_after_id for the next call. Defaults to 500 entries, clamps limit to 1000, and sets has_more when the batch fills the limit. An empty batch preserves after_id."
		}
		if strings.HasPrefix(route.Path, "/admin/object-translations/") {
			route.Description += " Writes and deletes affect instance translations only; shipped system translations are preserved."
		}
	}
	if route.ResponseShape == ResponsePage || route.ResponseShape == ResponsePageMetadata {
		upsertParameter(route, integerQuery("page", "One-based page number.", 0, defaultPage))
		upsertParameter(route, integerQuery("page_size", "Maximum number of resources to return.", maxPageSize, defaultPageSize))
	}
	switch route.Method + " " + route.Path {
	case "GET /workspaces/{workspace_id}/overview-charts":
		route.Tag = "Workspaces"
		route.Summary = "Get date-bounded overview chart counts"
		route.Description = "Returns zero-filled daily counts for the current workspace/collection cohort, without item bodies or pagination. Dates are inclusive UTC calendar dates, at most 366 days. Completion is each item's first recorded transition from a non-completed status to a completed status; creation in a completed status is not inferred. Edits, reopening, and recompletion do not move or duplicate that event. Merged/deleted items are excluded. A collection must belong to this workspace and be visible to the caller; inaccessible scopes return 404. Unrequested series are omitted."
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
		for _, name := range []string{"from", "to"} {
			upsertParameter(route, ParameterMetadata{Name: name, In: "query", Required: true, Description: "Inclusive UTC date (YYYY-MM-DD).", Schema: map[string]any{"type": "string", "format": "date"}})
		}
		upsertParameter(route, positiveIDQuery("collection_id", "Optional visible collection belonging to this workspace; its current saved query restricts both series."))
		upsertParameter(route, ParameterMetadata{Name: "series", In: "query", Description: "Comma-separated requested series: created, completed, or both. Defaults to both.", Schema: map[string]any{"type": "string", "default": "created,completed"}})
		if !slices.Contains(route.DocumentedErrors, http.StatusBadRequest) {
			route.DocumentedErrors = append(route.DocumentedErrors, http.StatusBadRequest)
		}
	case "POST /workspaces/{workspace_id}/tickets/import/upload",
		"POST /workspaces/{workspace_id}/tickets/import/start":
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
	case "GET /workspaces/{workspace_id}/tickets/import/jobs/{job_id}":
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
		upsertParameter(route, ParameterMetadata{Name: "job_id", In: "path", Required: true, Description: "The import job identifier.", Schema: map[string]any{"type": "string"}})
	case "GET /workspaces/{workspace_id}/tickets/export":
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
	case "GET /workspaces/{workspace_id}/items/sla":
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
		upsertParameter(route, ParameterMetadata{Name: "ids", In: "query", Required: true, Description: "Comma-separated item identifiers to read. At most 200 ids per request; ids outside the workspace are ignored.", Schema: map[string]any{"type": "string", "minLength": 1}})
	case "POST /workspaces/{workspace_id}/actions/validate":
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
	case "GET /items/changes":
		upsertParameter(route, ParameterMetadata{Name: "since", In: "query", Description: "Exclusive change cursor. Omit to obtain a stable watermark before a full load.", Schema: map[string]any{"type": "integer", "format": "int64", "minimum": 0}})
		upsertParameter(route, ParameterMetadata{Name: "through", In: "query", Description: "Inclusive fixed watermark from the first page. Must be greater than or equal to since.", Schema: map[string]any{"type": "integer", "format": "int64", "minimum": 0}})
		upsertParameter(route, integerQuery("limit", "Maximum log events per page. Supply explicitly to enable incremental pagination; omitted limits preserve the full-reload fallback on overflow.", 500, 500))
	case "GET /items/{item_id}/comments", "GET /milestones/{milestone_id}/comments", "GET /workspaces/{workspace_id}/agent-runs", "GET /items/{item_id}/agent-runs", "GET /agent-runs/{run_id}/events":
		filtered := route.Parameters[:0]
		for _, parameter := range route.Parameters {
			if parameter.In != "query" || (parameter.Name != "before" && parameter.Name != "before_id" && parameter.Name != "since" && parameter.Name != "since_id" && parameter.Name != "after_id") {
				filtered = append(filtered, parameter)
			}
		}
		route.Parameters = filtered
		upsertParameter(route, ParameterMetadata{Name: "cursor", In: "query", Description: "Opaque continuation cursor returned by the preceding response. Cursors are operation-specific and cannot be combined with removed timestamp or ID boundaries.", Schema: map[string]any{"type": "string", "minLength": 1}})
		defaultSize := 50
		if route.Path == "/agent-runs/{run_id}/events" {
			defaultSize = 200
		}
		upsertParameter(route, integerQuery("page_size", "Maximum number of resources to return.", 200, defaultSize))
		if route.Path == "/items/{item_id}/comments" {
			upsertParameter(route, booleanQuery("include_reactions", "Attach grouped emoji reactions to each comment. Values true and 1 enable; omitted or other values leave reactions out.", false))
		}
	case "GET /comments/{comment_id}", "PATCH /comments/{comment_id}":
		upsertParameter(route, booleanQuery("include_reactions", "Attach grouped emoji reactions to the returned comment. Values true and 1 enable; omitted or other values leave reactions out.", false))
	case "POST /items/batch", "POST /assets/summaries", "POST /milestones/test-statistics", "POST /iterations/progress":
		removeQueryParameter(route, "ids")
	}

	switch route.Method + " " + route.Path {
	case "GET /time/projects/{project_id}/members", "POST /time/projects/{project_id}/members",
		"GET /time/projects/{project_id}/managers", "POST /time/projects/{project_id}/managers":
		route.Description += " Email is included only when the caller has user.list permission or is a system administrator; otherwise the email field is omitted. Project access alone does not grant email visibility."
	case "DELETE /items/{item_id}":
		upsertParameter(route, ParameterMetadata{Name: "cascade", In: "query", Description: "Delete the item and all descendants. Must be true or false; defaults to false.", Schema: map[string]any{"type": "boolean", "default": false}})
		route.Description = "Deletes only the item by default, detaching direct children so descendants survive. Set cascade=true to delete the entire subtree, including descendants in other workspaces. Requires item.delete in every workspace containing an item to delete; if the parent is deletable but the cascade is forbidden, returns 403 with \"This item can be deleted on its own, but cascade deletion is not permitted.\" and changes nothing. No blocking relationship details are disclosed. The operation locks the affected tree before authorization and deletion. Both modes return 204 with no response body. Unlike v1, cascading must be requested explicitly."
	case "GET /items/{item_id}":
		if !slices.Contains(route.DocumentedErrors, http.StatusBadRequest) {
			route.DocumentedErrors = append(route.DocumentedErrors, http.StatusBadRequest)
		}
		upsertParameter(route, ParameterMetadata{
			Name:        "item_id",
			In:          "path",
			Required:    true,
			Description: "Positive integer item ID, or a KEY-NUMBER item key when no integer ID is available. Numeric values are always resolved as IDs.",
			Schema: map[string]any{"oneOf": []any{
				map[string]any{"type": "integer", "minimum": 1, "example": 123},
				map[string]any{"type": "string", "pattern": "^[A-Za-z0-9]{2,10}-[1-9][0-9]*$", "example": "WI-1238"},
			}},
		})
	case "GET /workspaces":
		upsertParameter(route, stringQuery("ids", "Comma-separated workspace IDs to resolve directly, at most 200. When set, the response contains exactly those workspaces the caller can view; search and pagination are ignored."))
		upsertParameter(route, ParameterMetadata{Name: "personal", In: "query", Description: "Restricts results to personal (true) or non-personal (false) workspaces. Omit to include both.", Schema: map[string]any{"type": "boolean"}})
	case "GET /screens":
		upsertParameter(route, stringQuery("search", "Case-insensitive substring match on screen name and description."))
		upsertParameter(route, enumQuery("sort", "Sort field; prefix with '-' for descending order.", "name", "-name", "created_at", "-created_at", "updated_at", "-updated_at"))
		upsertParameter(route, booleanQuery("include_fields", "Includes each screen's configured field layout in the response.", false))
	case "GET /query-language/values":
		source := enumQuery("source", "Completion value catalog to search.",
			"workspaces", "statuses", "status_categories", "priorities", "users", "milestones", "iterations", "projects", "item_types", "labels")
		source.Required = true
		upsertParameter(route, source)
		valueField := enumQuery("value_field", "Resource field returned as the query-language value.", "id", "name", "key")
		valueField.Required = true
		upsertParameter(route, valueField)
		upsertParameter(route, stringQuery("q", "Case-insensitive value-label search text."))
		upsertParameter(route, integerQuery("limit", "Maximum number of completion values to return.", 100, defaultQLCompletionValueLimit))
	case "GET /milestones", "GET /workspaces/{workspace_id}/milestones":
		upsertParameter(route, positiveIDQuery("category_id", "Restricts results to one milestone category."))
		upsertParameter(route, stringQuery("status", "Restricts results to a milestone status."))
		upsertParameter(route, enumQuery("sort", "Sort field; prefix with '-' for descending order. ID is the stable final tie-breaker.", "position", "-position", "name", "-name", "target_date", "-target_date", "status", "-status", "created_at", "-created_at", "updated_at", "-updated_at"))
		if route.Path == "/milestones" {
			upsertParameter(route, booleanQuery("is_global", "Restricts results to global milestones instead of global and accessible-workspace milestones.", false))
		} else {
			upsertParameter(route, booleanQuery("include_global", "Includes global milestones alongside the workspace's own.", false))
		}
	case "GET /iterations", "GET /workspaces/{workspace_id}/iterations":
		upsertParameter(route, positiveIDQuery("type_id", "Restricts results to one iteration type."))
		upsertParameter(route, stringQuery("status", "Restricts results to an iteration status."))
		upsertParameter(route, enumQuery("sort", "Sort field; prefix with '-' for descending order. ID is the stable final tie-breaker.", "start_date", "-start_date", "end_date", "-end_date", "name", "-name", "status", "-status", "created_at", "-created_at", "updated_at", "-updated_at"))
		if route.Path == "/iterations" {
			upsertParameter(route, booleanQuery("is_global", "Restricts results to global iterations instead of global and accessible-workspace iterations.", false))
		} else {
			upsertParameter(route, booleanQuery("include_global", "Includes global iterations alongside the workspace's own.", false))
		}
	case "GET /time/worklogs":
		upsertParameter(route, positiveIDQuery("project_id", "Restricts worklogs to one time project."))
		upsertParameter(route, booleanQuery("mine", "Restricts results and totals to the authenticated user's own worklogs.", false))
		fallthrough
	case "GET /items/{item_id}/worklogs", "GET /time/projects/{project_id}/worklogs":
		upsertParameter(route, dateQuery("from", "Includes worklogs on or after this civil date."))
		upsertParameter(route, dateQuery("to", "Includes worklogs on or before this civil date."))
		upsertParameter(route, stringQuery("timezone", "IANA timezone that from/to are interpreted in; defaults to the caller's profile timezone."))
	case "GET /time/worklog-drafts",
		"GET /time/worklog-drafts/{draft_id}",
		"PATCH /time/worklog-drafts/{draft_id}",
		"DELETE /time/worklog-drafts/{draft_id}",
		"POST /time/worklog-drafts/{draft_id}/book":
		route.Tag = "Time tracking"
		route.Summary = map[string]string{
			"GET /time/worklog-drafts":                  "List draft worklogs",
			"GET /time/worklog-drafts/{draft_id}":       "Get a draft worklog",
			"PATCH /time/worklog-drafts/{draft_id}":     "Update a draft worklog",
			"DELETE /time/worklog-drafts/{draft_id}":    "Delete a draft worklog",
			"POST /time/worklog-drafts/{draft_id}/book": "Book a draft worklog",
		}[route.Method+" "+route.Path]
		route.Description = semanticRouteDescription(route.Method, route.Summary)
		if strings.Contains(route.Path, "{draft_id}") {
			upsertParameter(route, ParameterMetadata{Name: "draft_id", In: "path", Required: true, Description: "The draft worklog identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
		}
	case "GET /asset-sets/{asset_set_id}/assets":
		for _, name := range []string{"type_id", "category_id", "status_id"} {
			upsertParameter(route, stringQuery(name, "Restricts assets by "+strings.ReplaceAll(name, "_", " ")+"."))
		}
		upsertParameter(route, booleanQuery("include_subcategories", "Whether category filtering includes descendant categories.", true))
		upsertParameter(route, stringQuery("search", "Case-insensitive asset text search."))
		upsertParameter(route, stringQuery("ql", "Asset query-language expression applied after structured filters."))
	case "GET /asset-sets/{asset_set_id}/categories":
		upsertParameter(route, booleanQuery("tree", "Whether to return categories as a hierarchy.", false))
	case "GET /workspaces/{workspace_id}/test-cases":
		upsertParameter(route, stringQuery("q", "Case-insensitive lexical LIKE search across metadata, labels, steps and Gherkin. No semantic similarity ranking; % and _ remain LIKE wildcards."))
		upsertParameter(route, positiveIDQuery("label_id", "Restricts test cases to one label."))
		upsertParameter(route, positiveIDQuery("folder_id", "Restricts test cases to one folder; null selects unfiled cases."))
		upsertParameter(route, booleanQuery("all", "Whether to ignore the folder filter.", false))
	case "GET /workspaces/{workspace_id}/test-runs":
		for _, name := range []string{"assignee_id", "template_id", "plan_id"} {
			upsertParameter(route, positiveIDQuery(name, "Restricts test runs by "+strings.ReplaceAll(name, "_", " ")+"."))
		}
		upsertParameter(route, booleanQuery("unassigned", "Restricts results to unassigned test runs.", false))
		upsertParameter(route, booleanQuery("include_ended", "Whether ended test runs are included.", false))
	case "GET /workspaces/{workspace_id}/test-coverage/requirements", "GET /collections/{collection_id}/test-coverage/requirements":
		upsertParameter(route, enumQuery("covered", "Restricts results by coverage state.", "true", "false"))
		upsertParameter(route, positiveIDQuery("item_type_id", "Restricts requirements to one item type."))
		upsertParameter(route, stringQuery("search", "Case-insensitive requirement search."))
	case "GET /approvals/mine":
		upsertParameter(route, stringQuery("status", "Restricts approvals to one decision status."))
	case "GET /workspaces/{workspace_id}/pages/search":
		upsertParameter(route, stringQuery("q", "Page title and content search text."))
		upsertParameter(route, integerQuery("limit", "Maximum number of matches.", 100, 20))
	case "GET /time/projects", "GET /workspaces/{workspace_id}/time-projects":
		upsertParameter(route, stringQuery("status", "Restricts time projects to one status."))
	case "GET /link-types":
		upsertParameter(route, booleanQuery("include_inactive", "Whether inactive link types are included.", false))
	case "GET /links/batch":
		removeQueryParameter(route, "after_id")
		upsertParameter(route, stringQuery("ids", "Comma-separated item IDs. At most 100 IDs are recommended to remain within common proxy URL limits; duplicates use their first occurrence."))
		upsertParameter(route, stringQuery("ql", "Item query-language selector. Mutually exclusive with ids."))
		upsertParameter(route, ParameterMetadata{Name: "cursor", In: "query", Description: "Opaque per-item link cursor from next_cursor. Valid only with the same single explicit item ID and without ql.", Schema: map[string]any{"type": "string", "minLength": 1}})
		upsertParameter(route, enumQuery("sort", "Sort field; prefix with '-' for descending order.", "key", "-key", "created_at", "-created_at", "updated_at", "-updated_at"))
		upsertParameter(route, booleanQuery("include_custom_fields", "Whether linked item summaries include custom fields.", false))
	case "GET /links/search":
		upsertParameter(route, stringQuery("q", "Linkable resource search text."))
		upsertParameter(route, stringQuery("type", "Restricts matches to one entity type."))
		upsertParameter(route, integerQuery("limit", "Maximum number of matches.", 100, 20))
		upsertParameter(route, stringQuery("item_type_ids", "Comma-separated positive item-type IDs."))
	case "POST /agent-runs/{run_id}/cancel":
		upsertParameter(route, booleanQuery("force", "Whether to force the persisted run into the canceled state when cooperative cancellation cannot reach the worker.", false))
	case "GET /collections":
		upsertParameter(route, stringQuery("q", "Case-insensitive collection name substring. Surrounding whitespace is ignored; filtering and visibility checks precede pagination and totals."))
		upsertParameter(route, positiveIDQuery("workspace_id", "Restricts collections to one workspace."))
		upsertParameter(route, positiveIDQuery("category_id", "Restricts collections to one category."))
	case "GET /collections/{collection_id}":
		upsertParameter(route, ParameterMetadata{Name: "collection_id", In: "path", Required: true, Description: "Positive numeric collection ID or public_slug. Numeric keys resolve as IDs. Both forms enforce the same visibility checks and return 404 when inaccessible or missing.", Schema: map[string]any{"type": "string", "minLength": 1}})
	case "GET /collections/{collection_id}/board-configuration/bootstrap":
		upsertParameter(route, positiveIDQuery("workspace_id", "Workspace used for defaults when the collection has no saved board configuration."))
	case "PATCH /collections/{collection_id}/board-configuration":
		route.Tag = "Planning"
		route.Summary = "Patch collection board configuration"
		route.Description = semanticRouteDescription(route.Method, route.Summary)
		upsertParameter(route, ParameterMetadata{Name: "collection_id", In: "path", Required: true, Description: "The collection identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
	case "PATCH /workspaces/{workspace_id}/board-configuration":
		route.Tag = "Planning"
		route.Summary = "Patch workspace board configuration"
		route.Description = semanticRouteDescription(route.Method, route.Summary)
		upsertParameter(route, ParameterMetadata{Name: "workspace_id", In: "path", Required: true, Description: "The workspace identifier.", Schema: map[string]any{"type": "integer", "minimum": 1}})
	case "GET /condition-sets", "GET /approval-sets":
		upsertParameter(route, positiveIDQuery("workflow_id", "Restricts results to one workflow."))
	case "GET /workspaces/{workspace_id}/test-reports/summary":
		upsertParameter(route, positiveIDQuery("milestone_id", "Restricts the report to one milestone."))
		upsertParameter(route, integerQuery("days", "Number of recent civil days included in trend calculations.", 365, 30))
	case "GET /workspaces/{workspace_id}/test-reports/effectiveness":
		route.Description = "Ranks all workspace cases by observed defect-finding executions, then distinct linked Bugs, then case ID. One execution is one persisted run/case result in [since, until) with an execution timestamp and passed/failed/blocked/skipped status. Findings require a failed result linked to a same-workspace builtin Bug. Rate is findings/executions (0..1), null for zero executions. Milestone filters executions via their plan, not the case population. Missing links are not proof of ineffectiveness. Bounded to 100 cases per page. Offset pages independently sample a mutable ranking, not a consistent snapshot: concurrent executions, edits and links can shift rows even with a fixed time window. Deduplicate IDs and report sampling limits. Permission denials and missing workspaces return the same 404 envelope."
		upsertParameter(route, positiveIDQuery("milestone_id", "Restricts executions to plans in this milestone; all workspace cases remain visible."))
		upsertParameter(route, stringQuery("since", "Inclusive RFC3339 execution timestamp; defaults to 30 days before until."))
		upsertParameter(route, stringQuery("until", "Exclusive RFC3339 execution timestamp; defaults to now; maximum window 366 days."))
		upsertParameter(route, integerQuery("limit", "Cases per page; maximum 100.", 100, 50))
		upsertParameter(route, ParameterMetadata{Name: "offset", In: "query", Description: "Nonnegative case offset.", Schema: map[string]any{"type": "integer", "minimum": 0, "default": 0}})
	case "POST /workspaces/{workspace_id}/test-cases/bulk":
		route.Description = "Create, update or reversibly archive 1..50 cases. References must belong to this workspace and are checked before any write. Responses contain ordered zero-based per-case results; validation failures may coexist with successes. Each successful mutation is audited. Explicit steps and label_ids replace collections; omitted fields preserve values. Archive sets inactive without deleting history. Removing steps with recorded results is refused. Permission and cross-workspace denials use the same 404 envelope."
	case "GET /workspaces/{workspace_id}/test-coverage/items/{item_id}":
		route.Description = "Returns explicit Tests links for the ticket and its direct child criterion items. With no children, basis=item means coarse item-level traceability. Prose is not parsed and a link does not prove adequacy. Only same-workspace non-inactive cases count. Requires test.view and item.view. At most 100 criteria and 50 cases per criterion; totals and truncated disclose omitted data. Missing and inaccessible resources share the 404 envelope."
	case "DELETE /asset-sets/{asset_set_id}/roles/{assignment_id}":
		upsertParameter(route, enumQuery("type", "Assignment principal type.", "user", "group"))
	case "POST /workspaces/{workspace_id}/tickets/import/upload",
		"POST /workspaces/{workspace_id}/tickets/import/start",
		"GET /workspaces/{workspace_id}/tickets/import/jobs/{job_id}",
		"GET /workspaces/{workspace_id}/tickets/export":
		route.Tag = "Work items"
		route.Summary = map[string]string{
			"POST /workspaces/{workspace_id}/tickets/import/upload":       "Stage a ticket CSV import upload",
			"POST /workspaces/{workspace_id}/tickets/import/start":        "Start a ticket CSV import",
			"GET /workspaces/{workspace_id}/tickets/import/jobs/{job_id}": "Read ticket import progress",
			"GET /workspaces/{workspace_id}/tickets/export":               "Export tickets as CSV",
		}[route.Method+" "+route.Path]
	case "GET /items/changes":
		route.Description = "Returns visible changed and removed item IDs from a stable (since, through] window. Supply limit to page, passing next_cursor as since and the first watermark as through until has_more is false. Pages count log events before deduplication and membership filtering. Cursors ahead of the server require reset_required and a full reload. Omitting limit preserves the full-reload fallback on overflow."
		upsertParameter(route, booleanQuery("exclude_personal", "Exclude personal-workspace items from the change window. Values true and 1 enable exclusion.", false))
	case "GET /items/backlog":
		upsertParameter(route, booleanQuery("exclude_personal", "Exclude personal-workspace items before pagination and totals. Values true and 1 enable exclusion.", false))
	case "GET /items/search":
		route.Tag = "Work items"
		route.Summary = "Search items"
		for _, code := range []int{http.StatusBadRequest, http.StatusGatewayTimeout} {
			if !slices.Contains(route.DocumentedErrors, code) {
				route.DocumentedErrors = append(route.DocumentedErrors, code)
			}
		}
		slices.Sort(route.DocumentedErrors)
		route.Description = "Searches caller-visible items by case-insensitive title/description substring or exact KEY-NUMBER. A structured q is interpreted as CQL; explicit ql takes precedence. Empty queries list visible items. Repeated workspace_id, status and priority filters intersect with visibility before pagination and totals. Results are ordered by updated_at descending, then ID ascending."
		upsertParameter(route, stringQuery("q", "Text, exact item key or CQL; at most 500 bytes."))
		upsertParameter(route, stringQuery("ql", "Explicit CQL, taking precedence over q; at most 500 bytes."))
		upsertParameter(route, booleanQuery("exclude_personal", "Exclude personal-workspace items before pagination and totals. Values true and 1 enable exclusion.", false))
		for _, filter := range []struct {
			name string
			max  int
		}{{"workspace_id", 50}, {"status", 20}, {"priority", 10}} {
			upsertParameter(route, ParameterMetadata{Name: filter.name, In: "query", Description: "Repeated positive IDs to include.", Schema: map[string]any{"type": "array", "maxItems": filter.max, "items": map[string]any{"type": "integer", "minimum": 1}}})
		}
	case "GET /items":
		upsertParameter(route, booleanQuery("exclude_personal", "Exclude personal-workspace items before pagination and totals, including search, ql and collection_id selections. Values true and 1 enable exclusion; omitted or other values leave visibility unchanged.", false))
		upsertParameter(route, ParameterMetadata{Name: "completed_activity_days", In: "query", Description: "For completed items, include only those active within this many days. Incomplete items remain included.", Schema: map[string]any{"type": "integer", "minimum": 1, "maximum": 3650}})
		upsertParameter(route, booleanQuery("include_has_children", "Attach has_children to each row, true when the caller can view at least one child. Values true and 1 enable; omitted or other values leave the payload unchanged.", false))
	case "GET /items/level-counts":
		route.Tag = "Work items"
		route.Summary = "Count visible items per hierarchy level"
		route.Description = "Returns the filtered item count for each item-type hierarchy level, applying the same collection, sub-filter, and workspace scope as the item list. Sub-task (-1) is reported but is not a valid level-picker root."
	case "POST /items/hierarchy":
		route.Tag = "Work items"
		route.Summary = "Read the hierarchy below a set of roots"
		route.Description = "Returns the matching descendants of up to 500 root items, grouped by root and capped per root. The collection and sub-filter apply to the descendants; the recursive walk is not pruned by the filter, so a matching descendant under a filtered-out intermediate is still returned. Rows are ordered breadth-first so a truncated root keeps complete shallow levels. Inaccessible items and cross-workspace descendants the caller cannot view are omitted."
	case "POST /milestones/{milestone_id}/release":
		upsertParameter(route, ParameterMetadata{Name: "Idempotency-Key", In: "header", Description: "Caller-generated key that makes retries return the original release result.", Schema: map[string]any{"type": "string", "minLength": 1}})
	case "GET /openapi.json":
		upsertParameter(route, ParameterMetadata{Name: "If-None-Match", In: "header", Description: "Returns 304 when this value matches the current specification ETag.", Schema: map[string]any{"type": "string"}})
	}

	switch route.Method + " " + route.Path {
	case "GET /items/{item_id}":
		upsertParameter(route, booleanQuery("exclude_personal", "Return 404 for personal-workspace items. Values true and 1 enable exclusion; omitted or other values leave visibility unchanged.", false))
		route.Description = "Returns one authorization-checked item. A positive integer path value is resolved as the immutable item ID; only a non-numeric KEY-NUMBER value falls back to case-insensitive workspace-key lookup. Malformed references return 400, while missing or inaccessible items return the same 404 contract."
	case "GET /workspaces/{workspace_key}/items/{item_number}":
		upsertParameter(route, booleanQuery("exclude_personal", "Return 404 for personal-workspace items. Values true and 1 enable exclusion; omitted or other values leave visibility unchanged.", false))
	case "POST /items/batch", "POST /assets/summaries", "POST /milestones/test-statistics", "POST /iterations/progress":
		route.Description = "Returns a bounded projection for up to 500 IDs. IDs are deduplicated by first occurrence; visible matches preserve request order, and missing or unauthorized resources are omitted without revealing which case applied. Results reflect committed state at request time and are all-or-nothing on computation failure."
		if route.Path == "POST /items/batch" {
			upsertParameter(route, booleanQuery("exclude_personal", "Omit personal-workspace items from the response. Values true and 1 enable exclusion.", false))
		}
	case "GET /links/batch":
		route.Description = "Returns one-hop links for at most 100 explicit item IDs, or for one paged query-language selection. Explicit IDs retain first-occurrence order. Each item is capped independently and exposes an operation-bound next_cursor when more links exist; inaccessible links are omitted."
	case "GET /milestones/{milestone_id}/comments":
		route.Description = "Returns the milestone's comment feed, newest first, with at most 200 entries. Opaque next_cursor and refresh_cursor values preserve the exclusive timestamp-and-ID boundary without exposing its representation; total is returned on the first page only."
	case "GET /items/{item_id}/comments":
		route.Description = "Returns an authorization-filtered comment feed with at most 200 entries. Opaque next_cursor and refresh_cursor values preserve the exclusive timestamp-and-ID boundary without exposing its representation; partial comment pages are never returned on failure. Grouped reactions are attached only when include_reactions is true."
	case "GET /agent-runs/{run_id}/events":
		route.Description = "Returns up to 200 visible run events after an operation-bound opaque cursor. Events use stable ascending ID order, next_cursor resumes exclusively after the final returned event, and partial pages are never returned on failure."
	case "GET /workspaces/{workspace_id}/agent-runs", "GET /items/{item_id}/agent-runs":
		route.Description = "Returns at most 200 visible agent runs in stable newest-first ID order. next_cursor resumes exclusively before the final returned run; private verification runs and unauthorized runs are omitted."
	case "GET /items/{item_id}/detail-summary", "GET /workspaces/{workspace_key}/items/{item_number}/detail-summary":
		route.Description = "Returns an authorization-checked item-detail bootstrap projection from committed state. Independent optional sections report deterministic section_errors when they fail, so partial data is distinguishable from an empty section."
		upsertParameter(route, booleanQuery("exclude_personal", "Return 404 for personal-workspace items. Values true and 1 enable exclusion; omitted or other values leave visibility unchanged.", false))
	case "GET /workspaces/{workspace_id}/test-reports/summary":
		route.Description = "Computes an authorization-checked test summary from committed runs within the bounded 1-to-365-day window. The response is atomic and includes overall, trend, recent-failure, and recent-blocked projections."
	}
}

func removeQueryParameter(route *Route, name string) {
	filtered := route.Parameters[:0]
	for _, parameter := range route.Parameters {
		if parameter.In != "query" || parameter.Name != name {
			filtered = append(filtered, parameter)
		}
	}
	route.Parameters = filtered
}

func stringQuery(name, description string) ParameterMetadata {
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: map[string]any{"type": "string"}}
}

func positiveIDQuery(name, description string) ParameterMetadata {
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: map[string]any{"type": "integer", "minimum": 1}}
}

func integerQuery(name, description string, maximum, fallback int) ParameterMetadata {
	schema := map[string]any{"type": "integer", "minimum": 1, "default": fallback}
	if maximum > 0 {
		schema["maximum"] = maximum
	}
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: schema}
}

func booleanQuery(name, description string, fallback bool) ParameterMetadata {
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: map[string]any{"type": "boolean", "default": fallback}}
}

func dateQuery(name, description string) ParameterMetadata {
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: map[string]any{"type": "string", "format": "date"}}
}

func enumQuery(name, description string, values ...string) ParameterMetadata {
	return ParameterMetadata{Name: name, In: "query", Description: description, Schema: map[string]any{"type": "string", "enum": values}}
}

func upsertParameter(route *Route, parameter ParameterMetadata) {
	for index := range route.Parameters {
		if route.Parameters[index].Name == parameter.Name && route.Parameters[index].In == parameter.In {
			route.Parameters[index] = parameter
			return
		}
	}
	route.Parameters = append(route.Parameters, parameter)
}

func canonicalOperationID(method, path string) string {
	result := strings.ToLower(method)
	for _, part := range strings.FieldsFunc(path, func(value rune) bool {
		return value == '/' || value == '-' || value == '_' || value == '{' || value == '}'
	}) {
		if part == "" {
			continue
		}
		result += strings.ToUpper(part[:1]) + part[1:]
	}
	return result
}

func semanticRouteDescription(method, summary string) string {
	summary = strings.TrimSuffix(strings.TrimSpace(summary), ".")
	switch method {
	case http.MethodGet:
		return summary + ". Results include only resources visible to the authenticated caller; collections use their documented stable order and bounds."
	case http.MethodPost, http.MethodPut:
		return summary + ". The server validates resource ownership and command preconditions before persisting changes. Unknown JSON fields are rejected when the operation accepts a body."
	case http.MethodPatch:
		return summary + ". The operation uses JSON Merge Patch: omitted fields remain unchanged and documented nullable fields accept null. Unknown fields are rejected."
	case http.MethodDelete:
		return summary + ". The server verifies resource ownership and deletion preconditions before removing the resource."
	default:
		return summary + "."
	}
}

func validateRouteScopes(routes []route) error {
	for _, item := range routes {
		switch item.Exposure {
		case ExposureBoth, ExposureSession, ExposureBearer:
		default:
			return fmt.Errorf("v2: route %s %s has unknown exposure %q", item.Method, item.Path, item.Exposure)
		}
		bearerExposed := item.Exposure == ExposureBoth || item.Exposure == ExposureBearer
		switch item.Auth {
		case AuthPublic:
			if len(item.Scopes) != 0 {
				return fmt.Errorf("v2: public route %s %s declares token scopes", item.Method, item.Path)
			}
		case AuthAuthenticated:
			if !bearerExposed && (len(item.Scopes) != 0 || len(item.ScopesAny) != 0) {
				return fmt.Errorf("v2: session-only route %s %s declares token scopes", item.Method, item.Path)
			}
			if bearerExposed && len(item.Scopes) == 0 && len(item.ScopesAny) == 0 {
				return fmt.Errorf("v2: authenticated route %s %s declares no token scope", item.Method, item.Path)
			}
			if bearerExposed {
				if err := tokenauth.ValidateScopes(append(slices.Clone(item.Scopes), item.ScopesAny...)); err != nil {
					return fmt.Errorf("v2: route %s %s: %w", item.Method, item.Path, err)
				}
			}
		default:
			return fmt.Errorf("v2: route %s %s has unknown auth class %q", item.Method, item.Path, item.Auth)
		}
	}
	return nil
}

func registerMount(mux *http.ServeMux, prefix string, routes []route, deps Deps, session bool) {
	dispatch := Handler(func(w http.ResponseWriter, r *http.Request) error {
		if session && hasCRWBearer(r.Header.Get("Authorization")) {
			return newError(http.StatusUnauthorized, "invalid_token", "Bearer credentials are not accepted on the session API")
		}
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if path == "" {
			path = "/"
		}

		var allowed []string
		var selected *route
		var selectedValues map[string]string
		bestSpecificity := -1
		for i := range routes {
			item := &routes[i]
			if session && item.Exposure == ExposureBearer || !session && item.Exposure == ExposureSession {
				continue
			}
			pathValues, matched := matchPath(item.Path, path)
			if !matched {
				continue
			}
			if !slices.Contains(allowed, item.Method) {
				allowed = append(allowed, item.Method)
			}
			if item.Method != r.Method || routeSpecificity(item.Path) <= bestSpecificity {
				continue
			}
			selected = item
			selectedValues = pathValues
			bestSpecificity = routeSpecificity(item.Path)
		}
		if selected != nil {
			for name, value := range selectedValues {
				r.SetPathValue(name, value)
			}
			handler := selected.handler
			if selected.Path == "/items/search" && deps.SearchAllowed != nil {
				search := handler
				handler = func(w http.ResponseWriter, r *http.Request) error {
					if !deps.SearchAllowed(r) {
						return newError(http.StatusTooManyRequests, "rate_limited", "Too many search requests. Please try again later.")
					}
					return search(w, r)
				}
			}
			// Bound the database work of ordinary routes; auth and the handlers
			// above stay outside the deadline so a slow operation cannot be
			// mistaken for a credential failure. Routes that receive their
			// request body before doing database work start the budget
			// themselves after parsing (startDBBudget), so transfer time is
			// not charged to it.
			if deps.DBRequestTimeout > 0 {
				switch {
				case dbTimeoutDeferred(selected):
					r = r.WithContext(withDBBudgetDefault(r.Context(), deps.DBRequestTimeout))
					handler = mapDBDeadline(handler)
				case !dbTimeoutExempt(selected):
					handler = withDBRequestTimeout(deps.DBRequestTimeout)(handler)
				}
			}
			if selected.Auth == AuthAuthenticated {
				if deps.RateLimiter != nil {
					handler = limitRequests(deps.RateLimiter)(handler)
				}
				if session {
					handler = limitConcurrency(deps.Concurrency)(handler)
					if deps.CSRF != nil && !isSafeMethod(selected.Method) {
						handler = requireCSRF(deps.CSRF)(handler)
					}
					handler = requireSession(handler)
				} else {
					handler = limitConcurrency(deps.Concurrency)(handler)
					handler = requireBearer(deps.Tokens, selected.Scopes, selected.ScopesAny)(handler)
				}
			}
			// One recorder per request: handlers append, and the middleware
			// flushes after the handler returns so HTTP audit has a single
			// writer. Success events are gated on the handler outcome.
			recorder := logger.NewAuditRecorder()
			r = r.WithContext(logger.WithAuditRecorder(r.Context(), recorder))
			handlerErr := handler(w, r)
			deps.AdminAuditor.Flush(recorder, handlerErr == nil)
			return handlerErr
		}
		if len(allowed) > 0 {
			return methodNotAllowed(allowed)(w, r)
		}
		return notFound(w, r)
	})

	mounted := Adapt(deps.CORS(dispatch))
	if session {
		mounted = deps.SessionMiddleware(mounted)
	}
	// Method-specific subtree mounts coexist with the SPA's "GET /" fallback
	// under Go 1.27's ServeMux conflict rules. Dispatch still owns route-level
	// method selection so it can return the canonical 405 response.
	for _, method := range []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
	} {
		mux.Handle(method+" "+prefix, mounted)
		mux.Handle(method+" "+prefix+"/", mounted)
	}
}

func routeSpecificity(pattern string) int {
	score := 0
	for _, part := range strings.Split(strings.Trim(pattern, "/"), "/") {
		if !strings.HasPrefix(part, "{") {
			score++
		}
	}
	return score
}

func matchPath(pattern, path string) (map[string]string, bool) {
	patternParts := strings.Split(strings.Trim(pattern, "/"), "/")
	pathParts := strings.Split(strings.Trim(path, "/"), "/")
	if len(patternParts) != len(pathParts) {
		return nil, false
	}
	values := make(map[string]string)
	for i, part := range patternParts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			name := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
			if name == "" || pathParts[i] == "" {
				return nil, false
			}
			values[name] = pathParts[i]
			continue
		}
		if part != pathParts[i] {
			return nil, false
		}
	}
	return values, true
}

// dbBudgetKey carries the configured default database-work budget. Handlers on
// routes that receive their request body first read it when they start their
// own budget after parsing.
type dbBudgetKey struct{}

// withDBBudgetDefault records the configured database-work budget for a
// deferred route's handler. It installs no deadline: the handler decides when
// the database work starts.
func withDBBudgetDefault(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, dbBudgetKey{}, timeout)
}

// startDBBudget bounds the database work that follows request-body reception.
// The configured DB_REQUEST_TIMEOUT is the default; handlers on routes with a
// different request size or shape use startDBBudgetFor to override it. Routes
// that are not deferred have no configured budget, so this is a no-op there.
// Callers must cancel the returned context.
func startDBBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return startDBBudgetFor(ctx, 0)
}

// startDBBudgetFor is startDBBudget with a per-handler override. A positive
// override replaces the configured default for this request; zero or negative
// uses the default. Overrides should stay below the server's write timeout so
// the database call is canceled before the connection is severed.
func startDBBudgetFor(ctx context.Context, override time.Duration) (context.Context, context.CancelFunc) {
	timeout, _ := ctx.Value(dbBudgetKey{}).(time.Duration)
	if override > 0 {
		timeout = override
	}
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// withDBRequestTimeout bounds the database work an ordinary route performs. It
// derives a deadline from the request context so database calls observe
// cancellation, and maps a deadline to the stable database_deadline_exceeded
// response instead of a generic 500.
func withDBRequestTimeout(timeout time.Duration) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			return mapDBDeadline(next)(w, r.WithContext(ctx))
		}
	}
}

// mapDBDeadline maps an expired database budget to the stable 504 contract.
// Deferred handlers start the budget themselves after receiving the body, so
// this middleware only maps the outcome.
func mapDBDeadline(next Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		err := next(w, r)
		if errors.Is(err, context.DeadlineExceeded) {
			return newError(http.StatusGatewayTimeout, "database_deadline_exceeded", "The database request timed out.")
		}
		return err
	}
}

// dbTimeoutDeferred reports whether a route receives its request body before
// doing database work. Multipart handlers start the budget themselves once the
// body is parsed, so receiving the body does not consume it.
func dbTimeoutDeferred(route *route) bool {
	return strings.HasPrefix(route.RequestMediaType, "multipart/")
}

// dbTimeoutExempt reports whether a route manages its own deadline instead of
// the ordinary DB-request timeout. Binary and streaming responses are exempt
// automatically; the listed report/export jobs are intentionally long-running
// and opt out explicitly.
func dbTimeoutExempt(route *route) bool {
	switch route.ResponseMediaType {
	case "", "application/json":
	default:
		return true
	}
	switch route.Path {
	case "/configuration-sets/{configuration_set_id}/export",
		"/support/metrics/aggregate":
		return true
	}
	return false
}

func requireCSRF(validator csrfValidator) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if !validator.Allows(r) {
				return newError(http.StatusForbidden, "csrf_failed", "Cross-site request blocked")
			}
			return next(w, r)
		}
	}
}

// limitRequests enforces the shared rate-limit engine on a v2 handler chain.
// The decision runs inside the auth middleware, so the user key is available.
func limitRequests(limiter requestLimiter) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			result, ok := limiter.Decide(r)
			if !ok {
				return next(w, r)
			}
			for name, values := range result.HeaderValues() {
				for _, value := range values {
					w.Header().Set(name, value)
				}
			}
			if !result.Allowed {
				apiErr := newError(http.StatusTooManyRequests, "rate_limited", "Rate limit exceeded")
				apiErr.Headers = http.Header{"Retry-After": {strconv.Itoa(result.RetryAfterSeconds())}}
				return apiErr
			}
			return next(w, r)
		}
	}
}

func limitConcurrency(limiter concurrencyLimiter) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			user, ok := r.Context().Value(contextkeys.User).(*models.User)
			if !ok || user == nil {
				return newError(http.StatusUnauthorized, "authentication_required", "Authentication is required")
			}
			release, ok := limiter.Acquire(user.ID)
			if !ok {
				apiErr := newError(http.StatusTooManyRequests, "rate_limited", "Too many concurrent requests")
				apiErr.Headers = http.Header{"Retry-After": {"1"}}
				return apiErr
			}
			defer release()
			return next(w, r)
		}
	}
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func requireSession(next Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		user, ok := r.Context().Value(contextkeys.User).(*models.User)
		if !ok || user == nil {
			return newError(http.StatusUnauthorized, "authentication_required", "Authentication is required")
		}
		return next(w, r)
	}
}

func hasCRWBearer(header string) bool {
	return strings.HasPrefix(header, "Bearer crw_")
}

func requireBearer(tokens tokenAuthenticator, scopes, anyScopes []string) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			header := r.Header.Get("Authorization")
			if header == "" {
				return bearerError("authentication_required", "Bearer authentication is required")
			}
			if !strings.HasPrefix(header, "Bearer ") {
				return bearerError("invalid_token", "Authorization must use the Bearer scheme")
			}
			raw := strings.TrimPrefix(header, "Bearer ")
			if !strings.HasPrefix(raw, "crw_") {
				return bearerError("invalid_token", "Bearer token is invalid")
			}
			user, token, err := tokens.ValidateToken(raw)
			if err != nil || user == nil || token == nil {
				return bearerError("invalid_token", "Bearer token is invalid")
			}
			if !bearerScopesSatisfied(tokens, token, scopes, anyScopes) {
				apiErr := newError(http.StatusForbidden, "insufficient_permission", "Token lacks a required scope")
				details := map[string]any{"required": slices.Clone(scopes)}
				if len(anyScopes) > 0 {
					details["required_any"] = slices.Clone(anyScopes)
				}
				apiErr.Details = details
				return apiErr
			}
			ctx := context.WithValue(r.Context(), contextkeys.User, user)
			ctx = context.WithValue(ctx, contextkeys.APIToken, token)
			ctx = context.WithValue(ctx, contextkeys.AuthMethod, "bearer")
			return next(w, r.WithContext(ctx))
		}
	}
}

// bearerScopesSatisfied applies the route's scope requirement: every scope in
// scopes must be held, and when anyScopes is non-empty at least one of them
// must be held as well.
func bearerScopesSatisfied(tokens tokenAuthenticator, token *models.APIToken, scopes, anyScopes []string) bool {
	if !tokens.CheckTokenPermissions(token, scopes) {
		return false
	}
	if len(anyScopes) == 0 {
		return true
	}
	for _, scope := range anyScopes {
		if tokens.CheckTokenPermissions(token, []string{scope}) {
			return true
		}
	}
	return false
}

func bearerError(code, message string) *Error {
	apiErr := newError(http.StatusUnauthorized, code, message)
	apiErr.Headers = http.Header{"WWW-Authenticate": {`Bearer realm="windshift-api-v2"`}}
	return apiErr
}

func methodNotAllowed(methods []string) Handler {
	return func(http.ResponseWriter, *http.Request) error {
		apiErr := newError(http.StatusMethodNotAllowed, "method_not_allowed", "Method is not allowed for this resource")
		apiErr.Headers = http.Header{"Allow": {strings.Join(methods, ", ")}}
		return apiErr
	}
}

func notFound(http.ResponseWriter, *http.Request) error {
	return newError(http.StatusNotFound, "not_found", "Resource not found")
}

// storyPointRollupReader exposes the open-item story-point aggregate (GH #255).
type storyPointRollupReader interface {
	GroupOpenStoryPointsByAssignee(workspaceIDs []int) ([]repository.StoryPointsByAssigneeRow, error)
}
