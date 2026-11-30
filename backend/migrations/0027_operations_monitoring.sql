CREATE INDEX jobs_monitor_finished ON jobs(finished_at, status) WHERE finished_at IS NOT NULL;
CREATE INDEX jobs_monitor_status ON jobs(status, created_at);
