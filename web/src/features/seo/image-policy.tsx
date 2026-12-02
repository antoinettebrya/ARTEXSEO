"use client";

import { Input } from "@/components/ui/input";

export interface SEOImagePolicy {
  default_count: number;
  max_assets: number;
  max_body_uses: number;
  allow_featured: boolean;
  usage?: "" | "informative" | "decorative";
  purpose_guidance?: string;
  max_attempts: number;
  retry_unknown?: boolean;
  max_task_cost: number;
  max_daily_cost: number;
}

const defaultPolicy: SEOImagePolicy = {
  default_count: 1,
  max_assets: 3,
  max_body_uses: 3,
  allow_featured: true,
  max_attempts: 2,
  max_task_cost: 1000000,
  max_daily_cost: 5000000,
};

const counts = [
  ["default_count", "每篇默认图片数", 0, 8],
  ["max_assets", "每篇生成资产上限", 0, 8],
  ["max_body_uses", "每篇正文插图上限", 0, 8],
  ["max_attempts", "每张资产尝试上限", 1, 3],
] as const;

const budgets = [
  ["max_task_cost", "每篇配图及视觉审核预算（欧元）"],
  ["max_daily_cost", "每日配图及视觉审核预算（欧元）"],
] as const;

export function ImagePolicyFields({ policy, blocksAICost, onChange }: {
  policy?: SEOImagePolicy;
  blocksAICost: boolean;
  onChange: (policy?: SEOImagePolicy) => void;
}) {
  return (
    <fieldset className="space-y-3">
      <legend className="text-sm font-medium">自动配图</legend>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={!!policy} onChange={(event) => onChange(event.target.checked ? { ...defaultPolicy } : undefined)} />
        允许经视觉审核的图片随文章发布
      </label>
      {policy && <>
        <div className="grid gap-3 sm:grid-cols-2">
          {counts.map(([key, label, min, max]) => (
            <label key={key} className="space-y-1 text-sm">{label}
              <Input required type="number" min={min} max={max} value={policy[key]}
                onChange={(event) => onChange({ ...policy, [key]: Number(event.target.value) })} />
            </label>
          ))}
          {blocksAICost && budgets.map(([key, label]) => (
            <label key={key} className="space-y-1 text-sm">{label}
              <Input required type="number" min={0.000001} max={1000} step={0.000001} value={policy[key] / 1000000}
                onChange={(event) => onChange({ ...policy, [key]: Math.round(Number(event.target.value) * 1000000) })} />
            </label>
          ))}
        </div>
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={policy.retry_unknown ?? false}
            onChange={(event) => onChange({ ...policy, retry_unknown: event.target.checked })} />
          允许在生图或视觉审核结果未知时再次尝试，可能重复计费
        </label>
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={policy.allow_featured} onChange={(event) => onChange({ ...policy, allow_featured: event.target.checked })} />
          允许设置特色图片
        </label>
        <label className="flex items-center gap-2 text-sm">图片用途
          <select className="h-9 rounded-md border bg-background px-2" value={policy.usage ?? ""}
            onChange={(event) => onChange({ ...policy, usage: event.target.value as SEOImagePolicy["usage"] })}>
            <option value="">按正文需求选择</option>
            <option value="informative">仅信息性配图</option>
            <option value="decorative">仅装饰性配图</option>
          </select>
        </label>
        <label className="block space-y-1 text-sm">配图内容要求
          <Input maxLength={240} value={policy.purpose_guidance ?? ""}
            onChange={(event) => onChange({ ...policy, purpose_guidance: event.target.value })} />
        </label>
      </>}
    </fieldset>
  );
}
