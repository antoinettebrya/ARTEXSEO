package db

type migrationIdentity struct{ name, checksum string }

const (
	seoProfilesChecksum   = "cb80c4fda88119297a69027a88c1869c77ac85fa63e26647564fd7385acca4a5"
	seoTaskDomainChecksum = "d8d085081ba0417405b585cfc5eabe0173bded39d6331ddcaf825129b1c21425"
)

// These migrations belong to main at 9c3e3eb. Their existing receipts may
// coexist with the SEO schema. This binary does not replay their SQL.
var priorMainMigrations = [...]migrationIdentity{
	{"0016_chat_bridge_access.sql", "1d430564fe6ac8eca23316860a57c4639f3492589a138c7a887cf80db09a8b3a"},
	{"0017_legacy_fact_capture_provenance.sql", "a1912955fccba54e5af52189ea263d20b11ca7a401a3829fc5342b8131539376"},
	{"0018_chat_bridge_share_text.sql", "2bb504720f941d2d773dfcd9df62247347c3e4d3440249d423528a5980d56a58"},
	{"0019_chat_bridge_approvals.sql", "aae5fc54116500d4d1e211fefc5b35e306c8abf3329462e88280127216f38d2a"},
	{"0020_chat_bridge_chat_type_backfill.sql", "c63bfa19efba3b76fe6596f8437684c4a49cd6695ab9f7349695a7dfaf6838c3"},
	{"0021_planner_progress.sql", "faae9b71cec771786512d2805e524c17f100bf6c559604c9d3fae900458c3f78"},
	{"0022_target_gate_backfill.sql", "e480c01cdf5a117f09e0ded7ea5583a5fd89f93a6065c93138bb00b3a5fd4d95"},
	{"0023_task_scope_operator_approval.sql", "c97e4676c90dad1722349b77f7f8b4acc673f1ee31a7e463b34bbf0a6cc50582"},
	{"0024_task_scope_egress.sql", "6acbe3eaf7d731d85f8855d54a2b7f7046d55019b8905fef81945b7b6da9999e"},
}

// Recognize only exact, published receipts. R1/R2 used 16/17 for the same SQL
// that this binary ships at 25/26. Preserve those rows as the evidence of when
// the SQL ran; a recognized SEO receipt covers its new number without replay.
func historicalMigration(version int, receipt migrationIdentity, files map[int]migration) (lineage string, alias int) {
	profiles, taskDomain := files[25], files[26]
	if profiles.name != "0025_seo_llm_profiles.sql" || profiles.checksum != seoProfilesChecksum ||
		taskDomain.name != "0026_seo_task_domain.sql" || taskDomain.checksum != seoTaskDomainChecksum {
		return "", 0
	}
	switch {
	case version == 16 && receipt == (migrationIdentity{"0016_seo_llm_profiles.sql", seoProfilesChecksum}):
		return "seo-rebuild", 25
	case version == 17 && receipt == (migrationIdentity{"0017_seo_task_domain.sql", seoTaskDomainChecksum}):
		return "seo-rebuild", 26
	case version >= 16 && version <= 24 && receipt == priorMainMigrations[version-16]:
		return "main", 0
	}
	return "", 0
}
