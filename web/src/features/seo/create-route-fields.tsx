"use client";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

export interface SEOCreateRule {
  prefix: string;
  slug_prefix?: string;
}

export function CreateRouteFields({ rules, maximum, onChange }: {
  rules: SEOCreateRule[]; maximum: number; onChange: (rules: SEOCreateRule[]) => void;
}) {
  function update(index: number, change: Partial<SEOCreateRule>) {
    onChange(rules.map((rule, current) => current === index ? { ...rule, ...change } : rule));
  }
  return (
    <fieldset className="space-y-3 rounded-md border p-3">
      <legend className="px-1 font-medium text-sm">新文章目录规则</legend>
      {rules.map((rule, index) => (
        <div key={index} className="grid items-end gap-2 sm:grid-cols-[1fr_1fr_auto]">
          <label className="space-y-1 text-sm">
            目录前缀
            <Input required maxLength={159} value={rule.prefix} placeholder="/guides/"
              onChange={(event) => update(index, { prefix: event.target.value })} />
          </label>
          <label className="space-y-1 text-sm">
            Slug 前缀（可选）
            <Input maxLength={63} value={rule.slug_prefix ?? ""} placeholder="seo"
              onChange={(event) => update(index, { slug_prefix: event.target.value })} />
          </label>
          <Button type="button" size="sm" variant="outline" onClick={() => onChange(rules.filter((_, current) => current !== index))}>
            移除规则
          </Button>
        </div>
      ))}
      <Button type="button" size="sm" variant="outline" disabled={rules.length >= maximum}
        onClick={() => onChange([...rules, { prefix: "" }])}>
        添加目录规则
      </Button>
    </fieldset>
  );
}
