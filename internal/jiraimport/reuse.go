package jiraimport

type ReusableJob struct {
	ID         string
	ConfigJSON string
}

// ReusableJobs includes hidden imports because hiding a history row does not
// remove its data. A partial import can still have useful entity mappings.
func (s *Service) ReusableJobs(connectionID, jobID string) ([]ReusableJob, error) {
	rows, err := s.db.Query(`
		SELECT j.id, COALESCE(j.config_json, '')
		FROM jira_import_jobs j
		JOIN jira_import_connections c ON c.id = j.connection_id
		WHERE j.connection_id = ? AND c.deleted_at IS NULL
		  AND j.scope = 'work_items'
		  AND j.status IN ('completed', 'completed_with_errors', 'timed_out', 'failed')
		  AND (? = '' OR j.id = ?)
		ORDER BY COALESCE(j.completed_at, j.created_at) DESC, j.id DESC
	`, connectionID, jobID, jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var jobs []ReusableJob
	for rows.Next() {
		var job ReusableJob
		if err := rows.Scan(&job.ID, &job.ConfigJSON); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

type ReusableMappingRecord struct {
	JobID       string
	EntityType  string
	JiraID      string
	WindshiftID int
}

// ReusableMappingRecords resolves creation choices in job configs to the
// actual destinations written by the importer, including workspace aliases.
func (s *Service) ReusableMappingRecords(connectionID, jobID string) ([]ReusableMappingRecord, error) {
	rows, err := s.db.Query(`
		SELECT m.job_id, m.entity_type, m.jira_id, m.windshift_id
		FROM jira_import_id_mappings m
		JOIN jira_import_jobs j ON j.id = m.job_id
		WHERE j.connection_id = ? AND j.scope = 'work_items'
		  AND j.status IN ('completed', 'completed_with_errors', 'timed_out', 'failed')
		  AND (? = '' OR j.id = ?)
		  AND m.entity_type IN ('workspace', 'item_type', 'status', 'custom_field')
		  AND m.windshift_id > 0
	`, connectionID, jobID, jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var records []ReusableMappingRecord
	for rows.Next() {
		var record ReusableMappingRecord
		if err := rows.Scan(&record.JobID, &record.EntityType, &record.JiraID, &record.WindshiftID); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}
