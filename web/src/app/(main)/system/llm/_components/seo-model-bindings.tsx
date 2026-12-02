"use client";

import { type FormEvent, useCallback, useEffect, useState } from "react";

import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import type { LLMProfile, SEOModelBinding, SEOModelSettings } from "@/lib/types";

const newBinding = (role = ""): SEOModelBinding => ({
  role,
  revision: 0,
  primary_profile_id: "",
  backup_profile_ids: [],
});

export function SEOModelBindings({ profiles }: { profiles: LLMProfile[] }) {
  const [settings, setSettings] = useState<SEOModelSettings>();
  const [draft, setDraft] = useState(newBinding);
  const [linkLegacy, setLinkLegacy] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const load = useCallback(async () => {
    try {
      setSettings(await api.seoModelSettings());
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);
  useEffect(() => void load(), [load]);

  if (!settings) {
    return error ? (
      <div className="space-y-2">
        <p role="alert" className="text-destructive text-sm">
          {error}
        </p>
        <Button variant="outline" onClick={() => void load()}>
          {t("Retry")}
        </Button>
      </div>
    ) : (
      <p role="status" className="text-muted-foreground text-sm">
        {t("Loading…")}
      </p>
    );
  }

  const profileByID = new Map(profiles.map((profile) => [profile.id, profile]));
  const statuses = new Map(settings.profiles.map((status) => [status.profile_id, status]));
  const primary = statuses.get(draft.primary_profile_id);
  const roleNames = new Set([
    "seo_image_gen",
    "seo_visual_qa",
    ...settings.legacy_roles.map((item) => item.role),
    ...settings.bindings.map((item) => item.role),
  ]);
  const compatible = (p?: LLMProfile) => Boolean(p && (
    draft.role === "seo_image_gen" ? p.image_generation :
      draft.role === "seo_visual_qa" ? p.vision_input && !p.image_generation : !p.image_generation
  ));
  const usableBackup = (id: string) => {
    const p = profileByID.get(id);
    return Boolean(statuses.get(id)?.usable && compatible(p) && (!p?.pool_exclude || draft.role === "seo_image_gen"));
  };
  const backupIDs = new Set([...draft.backup_profile_ids, ...profiles.filter((p) => usableBackup(p.id)).map((p) => p.id)]);
  const legacy = settings.legacy_roles.find((item) => item.role === draft.role);
  const draftBackupsValid = draft.backup_profile_ids.every(usableBackup);

  function chooseRole(role: string) {
    const stored = settings?.bindings.find((binding) => binding.role === role);
    setDraft(stored ?? newBinding(role));
    setLinkLegacy(!stored && Boolean(settings?.legacy_roles.some((item) => item.role === role)));
    setError("");
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSaving(true);
    setError("");
    try {
      const saved = await api.saveSEOModelBinding({
        ...draft,
        legacy_role_revision: linkLegacy ? legacy?.revision : undefined,
      });
      setDraft(saved);
      setLinkLegacy(false);
      setSettings(
        (current) =>
          current && {
            ...current,
            bindings: [...current.bindings.filter((item) => item.role !== saved.role), saved],
          },
      );
      toast.success(t("SEO model binding saved"));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function revokePrimary() {
    if (!window.confirm(t("Revoke this Profile for all SEO tasks and saved revisions?"))) return;
    setSaving(true);
    setError("");
    try {
      await api.revokeSEOModelProfile(draft.primary_profile_id);
      setSettings(
        (current) =>
          current && {
            ...current,
            profiles: current.profiles.map((item) =>
              item.profile_id === draft.primary_profile_id ? { ...item, usable: false, revoked: true } : item,
            ),
          },
      );
      toast.success(t("Profile revoked for SEO"));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setSaving(false);
    }
  }

  return (
    <form onSubmit={save} className="max-w-2xl">
      <fieldset disabled={saving} className="space-y-4">
        <div className="space-y-2">
          <Label htmlFor="seo-model-role">{t("SEO role")}</Label>
          <Input
            id="seo-model-role"
            list="seo-model-roles"
            required
            pattern="seo_[a-z][a-z0-9_]{0,59}"
            value={draft.role}
            onChange={(event) => chooseRole(event.target.value)}
            placeholder="seo_qa"
          />
          <datalist id="seo-model-roles">
            {Array.from(roleNames, (role) => (
              <option key={role} value={role} />
            ))}
          </datalist>
        </div>

        {legacy && draft.revision === 0 && (
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={linkLegacy} onChange={(event) => setLinkLegacy(event.target.checked)} />
            {t("Link legacy role revision {revision}", { revision: legacy.revision })}
            {legacy.model && <span className="text-muted-foreground">{legacy.model}</span>}
          </label>
        )}

        <div className="space-y-2">
          <Label htmlFor="seo-primary-profile">{t("Primary profile")}</Label>
          <select
            id="seo-primary-profile"
            required
            value={draft.primary_profile_id}
            className="h-9 w-full rounded-md border border-input bg-background px-3 text-sm"
            onChange={(event) => {
              const id = event.target.value;
              setDraft((value) => ({
                ...value,
                primary_profile_id: id,
                backup_profile_ids: value.backup_profile_ids.filter((backup) => backup !== id),
              }));
            }}
          >
            <option value="">{t("Select a profile")}</option>
            {draft.primary_profile_id && !profileByID.has(draft.primary_profile_id) && (
              <option value={draft.primary_profile_id} disabled>
                {t("Unavailable profile")} #{draft.primary_profile_id}
              </option>
            )}
            {profiles.map((profile) => (
              <option key={profile.id} value={profile.id} disabled={!statuses.get(profile.id)?.usable || !compatible(profile)}>
                {profile.name} · {profile.model}
                {statuses.get(profile.id)?.revoked ? ` · ${t("Revoked for SEO")}` : ""}
              </option>
            ))}
          </select>
        </div>

        {Array.from(backupIDs).some((id) => id !== draft.primary_profile_id) && (
          <fieldset className="space-y-2">
            <legend className="mb-2 font-medium text-sm">{t("Backup profiles in selection order")}</legend>
            {Array.from(backupIDs)
              .filter((id) => id !== draft.primary_profile_id)
              .map((id) => {
                const profile = profileByID.get(id);
                const selected = draft.backup_profile_ids.includes(id);
                return (
                  <label key={id} className="flex items-center gap-2 text-sm">
                    <input
                      type="checkbox"
                      checked={selected}
                      disabled={!selected && !usableBackup(id)}
                      onChange={(event) => {
                        const checked = event.target.checked;
                        setDraft((value) => ({
                          ...value,
                          backup_profile_ids: checked
                            ? [...value.backup_profile_ids, id]
                            : value.backup_profile_ids.filter((backup) => backup !== id),
                        }));
                      }}
                    />
                    {selected && (
                      <span className="text-muted-foreground">{draft.backup_profile_ids.indexOf(id) + 1}.</span>
                    )}
                    {profile?.name ?? `${t("Unavailable profile")} #${id}`}
                  </label>
                );
              })}
          </fieldset>
        )}

        {error && (
          <p role="alert" className="text-destructive text-sm">
            {error}
          </p>
        )}
        <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={!draft.role || !primary?.usable || !compatible(profileByID.get(draft.primary_profile_id)) || !draftBackupsValid}>
            {t("Save")}
          </Button>
          {primary && !primary.revoked && (
            <Button type="button" variant="outline" onClick={() => void revokePrimary()}>
              {t("Revoke SEO use")}
            </Button>
          )}
        </div>
      </fieldset>
    </form>
  );
}
