package services

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"windshift/internal/cql"
	"windshift/internal/database"
	"windshift/internal/repository"
)

// ErrAnalyticsCollectionNotFound is returned when an analytics collection does not exist.
var ErrAnalyticsCollectionNotFound = sql.ErrNoRows

// AnalyticsService provides analytics computations for collection/workspace data.
type AnalyticsService struct {
	db                database.Database
	now               func() time.Time
	workItemStaleness *WorkItemStalenessService
}

// NewAnalyticsService creates a new analytics service.
func NewAnalyticsService(db database.Database) *AnalyticsService {
	return &AnalyticsService{
		db:                db,
		now:               time.Now,
		workItemStaleness: NewWorkItemStalenessService(db),
	}
}

// GetCollectionWorkspaceIDContext is the request-aware collection ownership lookup.
func (s *AnalyticsService) GetCollectionWorkspaceIDContext(ctx context.Context, collectionID int) (int, error) {
	var workspaceID sql.NullInt64
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT workspace_id FROM collections WHERE id = ?`,
		collectionID,
	).Scan(&workspaceID); err != nil {
		return 0, err
	}
	if !workspaceID.Valid {
		return 0, nil
	}
	return int(workspaceID.Int64), nil
}

// DataQuality describes whether enough data exists for meaningful analytics.
type DataQuality struct {
	Sufficient bool   `json:"sufficient"`
	Reason     string `json:"reason,omitempty"`
}

// DatasetIteration describes an iteration attached to current cohort items and
// overlapping the requested date range.
type DatasetIteration struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	Status    string `json:"status"`
	TypeName  string `json:"type_name,omitempty"`
}

// DatasetSummary is the public summary of the resolved current cohort.
type DatasetSummary struct {
	TotalItems     int                `json:"total_items"`
	IterationCount int                `json:"iteration_count"`
	Iterations     []DatasetIteration `json:"iterations"`
	DateFrom       string             `json:"date_from"`
	DateTo         string             `json:"date_to"`
	CohortMode     string             `json:"cohort_mode"`
}

type dataset struct {
	Summary DatasetSummary
	Scope   datasetScope
}

// datasetScope selects the cohort's item IDs. Report queries join it instead of
// receiving a materialized ID list, so an unfiltered workspace report does not
// shuttle every item ID through Go before aggregating (WI-2396).
type datasetScope struct {
	selectSQL string
	args      []any
}

func (s datasetScope) empty() bool {
	return s.selectSQL == ""
}

// ResolveDatasetParams defines how to resolve the current analytics cohort.
type ResolveDatasetParams struct {
	WorkspaceID  int
	CollectionID int
	QLQuery      string
	UserID       int
	StartDate    time.Time
	EndDate      time.Time
}

// AnalyticsResult is the delivery-health response for the analytics page.
type AnalyticsResult struct {
	SchemaVersion int                   `json:"schema_version"`
	Dataset       DatasetSummary        `json:"dataset"`
	Health        WorkHealthResult      `json:"health"`
	Throughput    ThroughputResult      `json:"throughput"`
	AgingWIP      AgingWIPResult        `json:"aging_wip"`
	DeliveryTime  DeliveryTimeResult    `json:"delivery_time"`
	Capabilities  AnalyticsCapabilities `json:"capabilities"`
}

func (s *AnalyticsService) resolveDataset(ctx context.Context, params ResolveDatasetParams) (*dataset, error) {
	var (
		scope datasetScope
		err   error
	)
	switch {
	case params.CollectionID > 0:
		scope, err = s.resolveCollectionScope(ctx, params.CollectionID, params.UserID)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve collection: %w", err)
		}
	case params.QLQuery != "":
		scope, err = s.compileQLScope(ctx, params.QLQuery, params.WorkspaceID, params.UserID)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve QL query: %w", err)
		}
	default:
		scope = workspaceAnalyticsScope(params.WorkspaceID)
	}

	summary := DatasetSummary{
		TotalItems: 0,
		Iterations: []DatasetIteration{},
		DateFrom:   params.StartDate.Format("2006-01-02"),
		DateTo:     params.EndDate.Format("2006-01-02"),
		CohortMode: analyticsCohortMode(params),
	}
	if scope.empty() {
		return &dataset{Summary: summary, Scope: datasetScope{}}, nil
	}

	total, err := s.countScopeItems(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("failed to count dataset items: %w", err)
	}
	if total == 0 {
		return &dataset{Summary: summary, Scope: datasetScope{}}, nil
	}
	summary.TotalItems = total

	iterationIDs, err := s.scopeIterationIDs(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("failed to extract iteration IDs: %w", err)
	}
	iterations, err := s.loadIterations(ctx, iterationIDs, params.StartDate, params.EndDate)
	if err != nil {
		return nil, fmt.Errorf("failed to load iterations: %w", err)
	}
	summary.IterationCount = len(iterations)
	summary.Iterations = iterations

	return &dataset{Summary: summary, Scope: scope}, nil
}

func workspaceAnalyticsScope(workspaceID int) datasetScope {
	return datasetScope{
		selectSQL: `SELECT i.id FROM items i WHERE i.workspace_id = ?`,
		args:      []any{workspaceID},
	}
}

func (s *AnalyticsService) resolveCollectionScope(
	ctx context.Context,
	collectionID, userID int,
) (datasetScope, error) {
	var workspaceID sql.NullInt64
	var query sql.NullString
	err := s.db.QueryRowContext(
		ctx,
		`SELECT workspace_id, ql_query FROM collections WHERE id = ?`,
		collectionID,
	).Scan(&workspaceID, &query)
	if err != nil {
		return datasetScope{}, fmt.Errorf("collection not found: %w", err)
	}
	if !query.Valid || strings.TrimSpace(query.String) == "" {
		return datasetScope{}, nil
	}

	effectiveWorkspaceID := 0
	if workspaceID.Valid {
		effectiveWorkspaceID = int(workspaceID.Int64)
	}
	return s.compileQLScope(ctx, query.String, effectiveWorkspaceID, userID)
}

// compileQLScope turns a saved QL filter into the item-ID relation every
// analytics aggregate joins. It no longer executes the filter just to collect
// IDs in Go.
func (s *AnalyticsService) compileQLScope(
	ctx context.Context,
	query string,
	workspaceID, userID int,
) (datasetScope, error) {
	if strings.TrimSpace(query) == "" {
		return datasetScope{}, nil
	}

	workspaceMap, err := s.buildWorkspaceMap(ctx)
	if err != nil {
		return datasetScope{}, err
	}
	customFieldMap, err := repository.NewItemRepository(s.db).GetCQLCustomFieldMap()
	if err != nil {
		return datasetScope{}, fmt.Errorf("failed to build custom field map: %w", err)
	}

	resolvedQuery := cql.SubstituteFunctions(query, cql.UserContext(userID))
	evaluator := cql.NewEvaluator(workspaceMap, customFieldMap, s.db.GetDriverName())
	sqlWhere, sqlArgs, err := evaluator.EvaluateToSQL(resolvedQuery)
	if err != nil {
		return datasetScope{}, fmt.Errorf("CQL evaluation failed: %w", err)
	}
	if sqlWhere == "" {
		return datasetScope{}, nil
	}

	selectSQL := fmt.Sprintf(`SELECT i.id %s WHERE (%s)`, repository.ItemListFilterFromClause(), sqlWhere)
	if workspaceID > 0 {
		selectSQL += ` AND i.workspace_id = ?`
		sqlArgs = append(sqlArgs, workspaceID)
	}
	return datasetScope{selectSQL: selectSQL, args: sqlArgs}, nil
}

func (s *AnalyticsService) countScopeItems(ctx context.Context, scope datasetScope) (int, error) {
	var count int
	if err := s.db.QueryRowContext(
		ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM (%s) cohort`, scope.selectSQL),
		scope.args...,
	).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *AnalyticsService) scopeIterationIDs(ctx context.Context, scope datasetScope) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT DISTINCT i.iteration_id
		FROM items i
		JOIN (%s) cohort ON cohort.id = i.id
		WHERE i.iteration_id IS NOT NULL
	`, scope.selectSQL), scope.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int, 0)
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan analytics iteration ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Ints(ids)
	return ids, nil
}

func (s *AnalyticsService) buildWorkspaceMap(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, key FROM workspaces`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	workspaceMap := make(map[string]int)
	for rows.Next() {
		var id int
		var name, key string
		if err := rows.Scan(&id, &name, &key); err != nil {
			return nil, fmt.Errorf("scan analytics workspace map: %w", err)
		}
		workspaceMap[fmt.Sprintf("%d", id)] = id
		workspaceMap[name] = id
		workspaceMap[key] = id
	}
	return workspaceMap, rows.Err()
}

func (s *AnalyticsService) loadIterations(
	ctx context.Context,
	iterationIDs []int,
	startDate, endDate time.Time,
) ([]DatasetIteration, error) {
	if len(iterationIDs) == 0 {
		return []DatasetIteration{}, nil
	}

	iterations := make([]DatasetIteration, 0, len(iterationIDs))
	for _, chunk := range analyticsIDChunks(iterationIDs) {
		placeholders, args := analyticsIDArgs(chunk)
		args = append(args, endDate.Format("2006-01-02"), startDate.Format("2006-01-02"))
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
			SELECT i.id, i.name, i.start_date, i.end_date, i.status,
			       COALESCE(it.name, '')
			FROM iterations i
			LEFT JOIN iteration_types it ON i.type_id = it.id
			WHERE i.id IN (%s)
			  AND i.start_date <= ? AND i.end_date >= ?
		`, placeholders), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var iteration DatasetIteration
			if err := rows.Scan(
				&iteration.ID,
				&iteration.Name,
				&iteration.StartDate,
				&iteration.EndDate,
				&iteration.Status,
				&iteration.TypeName,
			); err != nil {
				rows.Close()
				return nil, err
			}
			iterations = append(iterations, iteration)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	sort.Slice(iterations, func(i, j int) bool {
		if iterations[i].StartDate != iterations[j].StartDate {
			return iterations[i].StartDate < iterations[j].StartDate
		}
		return iterations[i].ID < iterations[j].ID
	})
	return iterations, nil
}
