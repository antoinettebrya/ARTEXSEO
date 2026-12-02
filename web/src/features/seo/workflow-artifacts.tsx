import { t } from "@/i18n";

type Value = string | number | boolean | string[] | Record<string, number>;

export interface WorkflowArtifact {
  path: string;
  evidence_ids: string[];
  details: Record<string, Value>;
  basis: { tool: string; path: string; evidence_id: string; facts: Record<string, Value> }[];
}

const labels: Record<string, string> = {
  focus: "Research focus",
  finding: "Finding",
  next_check: "Next check",
  query: "Search query",
  intent: "Search intent",
  assessment: "Assessment",
  check: "Check",
  severity: "Severity",
  working_title: "Working title",
  audience: "Audience",
  objective: "Objective",
  outline: "Outline",
  field: "Page field",
  suggestion: "Suggested value",
  reason: "Reason",
  target_path: "Destination path",
  anchor: "Anchor text",
  placement: "Placement",
  purpose: "Purpose",
  usage: "Image use",
  aspect_ratio: "Aspect ratio",
  alt_text: "Alt text",
  rights_requirements: "Rights to verify",
  review_focus: "Bridge review focus",
  review_note: "Review note",
  version_id: "Source version",
  captured_at: "Capture time",
  observed_at: "Observation time",
  start_date: "Start date",
  end_date: "End date",
  result_types: "Recorded search result types",
  http_status: "HTTP status",
  status_code: "HTTP status",
  canonical_state: "Canonical status",
  robots: "Meta robots",
  robots_header: "X-Robots-Tag",
  jsonld_count: "JSON-LD items",
  jsonld_invalid: "Invalid JSON-LD items",
  content_status: "Capture coverage",
  image_count: "Captured image count",
  image_capture_status: "Image capture coverage",
  connection_revision: "Connection revision",
  profile_hash: "Verified profile fingerprint",
  verified_at: "Verification time",
  revisions: "Revision capability",
  mapping_status: "Recorded mapping",
  object_type: "Object type",
  object_id: "Object ID",
  remote_version: "Remote version",
  remote_revision_id: "WordPress revision ID",
  title: "Title",
  description: "Description",
  search_volume: "Search volume",
  clicks: "Clicks",
  impressions: "Impressions",
  position: "Average position",
  keyword: "Keyword",
  language: "Language",
  device: "Device",
};

const choices: Record<string, Record<string, string>> = {
  focus: { page: "Page capture", visibility: "Search visibility", serp: "Search results" },
  field: { title: "Title", description: "Description", h1: "H1" },
  usage: { informative: "Informative image", decorative: "Decorative image" },
  review_focus: { connection: "Connection", page_mapping: "Page mapping", recorded_version: "Recorded object version" },
  mapping_status: {
    recorded_version: "Recorded object version",
    mapped_without_version: "Mapping without saved version",
    ambiguous: "Multiple recorded mappings",
    missing: "Missing",
  },
};

function Fields({ fields }: { fields: Record<string, Value> }) {
  return (
    <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[minmax(8rem,auto)_1fr]">
      {Object.entries(fields).map(([key, value]) => (
        <div className="contents" key={key}>
          <dt className="text-muted-foreground">{t(labels[key] ?? key)}</dt>
          <dd className="min-w-0 break-words">
            {Array.isArray(value) ? (
              <ol className="list-decimal pl-4">{value.map((item, i) => <li key={i}>{item}</li>)}</ol>
            ) : typeof value === "object" ? (
              Object.entries(value).map(([name, count]) => `${name} ${count}`).join(" · ")
            ) : typeof value === "boolean" ? (
              t(value ? "Yes" : "No")
            ) : (
              typeof value === "string" && choices[key]?.[value] ? t(choices[key][value]) : String(value)
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

export function WorkflowArtifacts({ artifacts, version }: { artifacts: WorkflowArtifact[]; version?: number }) {
  return (
    <section className="space-y-2" aria-label={t("Specialist output")}>
      <h4 className="font-medium">
        {t("Specialist output")}
        {version && <span className="ml-2 text-xs text-muted-foreground">{t("Contract v{version}", { version })}</span>}
      </h4>
      {artifacts.map((artifact, index) => (
        <article className="space-y-2 rounded-md bg-muted/40 p-3" key={index}>
          <code className="break-all">{artifact.path}</code>
          <Fields fields={artifact.details} />
          {artifact.basis.map((ref) => (
            <div className="space-y-1 border-t pt-2 text-xs" key={ref.evidence_id + ref.path}>
              <p className="break-all">{t(ref.tool)} · <code>{ref.path}</code> · {ref.evidence_id}</p>
              <Fields fields={ref.facts} />
            </div>
          ))}
        </article>
      ))}
    </section>
  );
}
