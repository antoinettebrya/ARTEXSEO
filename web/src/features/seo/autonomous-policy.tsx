"use client";

import { useState, type FormEvent } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { t } from "@/i18n";

export interface AutomationSettings {
  allowed_content_types: string[];
  allowed_paths: string[];
  allowed_actions: string[];
  allowed_languages: string[];
  required_reviewer_profiles?: number[];
  required_final_qa_profiles?: number[];
  max_daily_proposals: number;
  max_daily_repairs: number;
  max_daily_operations: number;
  max_task_tokens: number;
  max_daily_tokens: number;
  max_auto_repair_rounds: number;
}

export interface AutomationPolicy {
  policy_id: string;
  revision: number;
  enabled: boolean;
  settings: AutomationSettings;
}

export interface PolicyChange {
  revision: number;
  settings: AutomationSettings;
  enabled: boolean;
}

const limits = [
  ["max_daily_proposals", "Daily proposal limit", 1],
  ["max_daily_repairs", "Daily repair limit", 0],
  ["max_daily_operations", "Daily authorization limit", 1],
  ["max_task_tokens", "Task token limit", 16000],
  ["max_daily_tokens", "Daily token limit", 16000],
  ["max_auto_repair_rounds", "Automatic repair rounds", 0, 3],
] as const;

const actions = ["create_body_draft", "update_body_blocks"] as const;

export function AutomationPolicyForm({
  policy, paths, working, onSave,
}: {
  policy: AutomationPolicy | null;
  paths: string[];
  working: boolean;
  onSave: (change: PolicyChange) => void;
}) {
  const [enabled, setEnabled] = useState(policy?.enabled ?? false);
  const [settings, setSettings] = useState<AutomationSettings>(policy?.settings ?? {
    allowed_paths: [],
    allowed_actions: ["create_body_draft"],
    allowed_content_types: ["article"],
    allowed_languages: ["en"],
    max_daily_proposals: 5,
    max_daily_repairs: 9,
    max_daily_operations: 5,
    max_task_tokens: 200000,
    max_daily_tokens: 400000,
    max_auto_repair_rounds: 3,
  });
  const [languages, setLanguages] = useState(settings.allowed_languages.join(", "));
  const [reviewers, setReviewers] = useState(settings.required_reviewer_profiles?.join(", ") ?? "");
  const [finalProfiles, setFinalProfiles] = useState(settings.required_final_qa_profiles?.join(", ") ?? "");
  const strings = (value: string) => value.split(",").map((item) => item.trim()).filter(Boolean);
  function submit(event: FormEvent) {
    event.preventDefault();
    onSave({
      revision: policy?.revision ?? 0,
      enabled,
      settings: {
        ...settings,
        allowed_languages: strings(languages),
        required_reviewer_profiles: strings(reviewers).map(Number),
        required_final_qa_profiles: strings(finalProfiles).map(Number),
      },
    });
  }
  function toggle(field: "allowed_paths" | "allowed_actions", value: string, selected: boolean) {
    setSettings((before) => ({
      ...before, [field]: selected ? [...before[field], value] : before[field].filter((item) => item !== value),
    }));
  }
  return (
    <form className="space-y-4" onSubmit={submit}>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} />
        {t("Enable content automation")}
      </label>
      <fieldset className="space-y-2">
        <legend className="font-medium text-sm">{t("Approved paths")}</legend>
        <div className="flex flex-wrap gap-3">
          {paths.map((path) => (
            <label key={path} className="flex items-center gap-2 break-all text-sm">
              <input type="checkbox" checked={settings.allowed_paths.includes(path)}
                onChange={(event) => toggle("allowed_paths", path, event.target.checked)} />
              {path}
            </label>
          ))}
        </div>
      </fieldset>
      <fieldset className="space-y-2">
        <legend className="font-medium text-sm">{t("Allowed actions")}</legend>
        <div className="flex flex-wrap gap-3">
          {actions.map((action) => (
            <label key={action} className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={settings.allowed_actions.includes(action)}
                onChange={(event) => toggle("allowed_actions", action, event.target.checked)} />
              {t(action)}
            </label>
          ))}
        </div>
      </fieldset>
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <label className="space-y-1 text-sm">
          {t("Allowed language codes")}
          <Input value={languages} onChange={(event) => setLanguages(event.target.value)} required />
        </label>
        <label className="space-y-1 text-sm">
          {t("Allowed Reviewer Profile IDs")}
          <Input value={reviewers} onChange={(event) => setReviewers(event.target.value)} />
        </label>
        <label className="space-y-1 text-sm">
          {t("Allowed Final QA Profile IDs")}
          <Input value={finalProfiles} onChange={(event) => setFinalProfiles(event.target.value)} />
        </label>
        {limits.map(([key, label, min, max]) => (
          <label className="space-y-1 text-sm" key={key}>
            {t(label)}
            <Input type="number" value={settings[key]} min={min} max={max} step={1}
              onChange={(event) => setSettings({ ...settings, [key]: Number(event.target.value) })} required />
          </label>
        ))}
      </div>
      <div className="flex flex-wrap gap-2">
        <Button disabled={working || !settings.allowed_paths.length || !settings.allowed_actions.length}>{t("Save policy")}</Button>
        {policy?.enabled && <Button type="button" variant="destructive" disabled={working}
          onClick={() => onSave({ revision: policy.revision, enabled: false, settings: policy.settings })}>
          {t("Emergency stop")}
        </Button>}
      </div>
    </form>
  );
}
