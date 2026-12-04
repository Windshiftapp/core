package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"windshift/internal/jiraimport"
	"windshift/internal/sanitize"
)

type jiraMappingChoice struct {
	WindshiftID int  `json:"windshift_id,omitempty"`
	Skip        bool `json:"skip,omitempty"`
}

// Choices are keyed by entity type and Jira identity (project key for
// workspaces). An empty choice in a repeat plan means the previous operation
// has no recorded destination and needs review.
type jiraMappingChoices map[string]map[string]jiraMappingChoice

type jiraRepeatImport struct {
	ProjectKeys    []string           `json:"project_keys"`
	OpenIssuesOnly bool               `json:"open_issues_only"`
	Choices        jiraMappingChoices `json:"choices"`
}

type jiraStoredImport struct {
	ProjectKeys    []string       `json:"project_keys"`
	OpenIssuesOnly bool           `json:"open_issues_only"`
	Mappings       ImportMappings `json:"mappings"`
}

// GetRepeatImport returns the selected job's editable mapping choices. The
// job config stays server-side, along with credentials and execution options.
func (h *JiraImportHandler) GetRepeatImport(w http.ResponseWriter, r *http.Request) {
	connectionID := r.URL.Query().Get("connection_id")
	sanitize.Apply(&connectionID, sanitize.ShortIdentifier)
	if connectionID == "" {
		respondValidationError(w, r, "connection_id is required")
		return
	}

	plan, err := h.loadJiraMappingChoices(connectionID, r.PathValue("jobId"))
	if errors.Is(err, jiraimport.ErrJobNotFound) {
		respondNotFound(w, r, "repeatable import job")
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, plan)
}

func (h *JiraImportHandler) loadJiraMappingChoices(connectionID, jobID string) (jiraRepeatImport, error) {
	plan := jiraRepeatImport{Choices: make(jiraMappingChoices)}
	jobs, err := h.imports.ReusableJobs(connectionID, jobID)
	if err != nil {
		return plan, err
	}
	if len(jobs) == 0 {
		if jobID != "" {
			return plan, jiraimport.ErrJobNotFound
		}
		return plan, nil
	}
	records, err := h.imports.ReusableMappingRecords(connectionID, jobID)
	if err != nil {
		return plan, err
	}
	resolved := make(map[string]map[[2]string]int)
	for _, record := range records {
		if resolved[record.JobID] == nil {
			resolved[record.JobID] = make(map[[2]string]int)
		}
		resolved[record.JobID][[2]string{record.EntityType, record.JiraID}] = record.WindshiftID
	}

	exact := jobID != ""
	for _, job := range jobs {
		var config jiraStoredImport
		if err := json.Unmarshal([]byte(job.ConfigJSON), &config); err != nil {
			if exact {
				return plan, fmt.Errorf("decode repeat import configuration: %w", err)
			}
			continue
		}
		if exact {
			if len(config.ProjectKeys) == 0 {
				return plan, jiraimport.ErrJobNotFound
			}
			plan.ProjectKeys = config.ProjectKeys
			plan.OpenIssuesOnly = config.OpenIssuesOnly
		}
		plan.Choices.addJob(config.Mappings, resolved[job.ID], exact)
	}
	return plan, nil
}

func (choices jiraMappingChoices) addJob(mappings ImportMappings, resolved map[[2]string]int, exact bool) {
	add := func(kind, jiraID string, target *int, skip bool) {
		choice := jiraMappingChoice{Skip: skip}
		if !skip {
			choice.WindshiftID = resolved[[2]string{kind, jiraID}]
			if choice.WindshiftID == 0 && target != nil {
				choice.WindshiftID = *target
			}
		}
		// A skip or an incomplete mapping belongs to the individual job.
		// The newest completed association wins across separate batches.
		if jiraID == "" || (!exact && choice.WindshiftID == 0) {
			return
		}
		if choices[kind] == nil {
			choices[kind] = make(map[string]jiraMappingChoice)
		}
		if _, exists := choices[kind][jiraID]; !exists {
			choices[kind][jiraID] = choice
		}
	}

	for _, mapping := range mappings.Workspaces {
		add("workspace", normalizeJiraProjectKey(mapping.JiraKey), mapping.WindshiftID, false)
	}
	for _, mapping := range mappings.IssueTypes {
		for _, id := range mapping.JiraIDs {
			add("item_type", id, mapping.WindshiftID, false)
		}
	}
	for _, mapping := range mappings.Statuses {
		for _, id := range mapping.JiraIDs {
			add("status", id, mapping.WindshiftID, false)
		}
	}
	for _, mapping := range mappings.CustomFields {
		add("custom_field", mapping.JiraID, mapping.WindshiftID, mapping.Action == "skip")
	}
}
