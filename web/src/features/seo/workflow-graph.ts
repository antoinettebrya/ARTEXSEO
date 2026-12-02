export function stageColumns<T extends { key: string; depends_on: string[] }>(stages: T[]) {
  const keys = new Map(stages.map((stage) => [stage.key, stage]));
  const depths = new Map<string, number>();
  function depth(key: string, visited = new Set<string>()): number {
    const cached = depths.get(key);
    if (cached !== undefined) return cached;
    const stage = keys.get(key);
    if (!stage || visited.has(key)) return 0;
    const next = new Set(visited).add(key);
    const dependencies = stage.depends_on.filter((dependency) => keys.has(dependency));
    const value = dependencies.length ? 1 + Math.max(...dependencies.map((dependency) => depth(dependency, next))) : 0;
    depths.set(key, value);
    return value;
  }
  const columns: T[][] = [];
  for (const stage of stages) (columns[depth(stage.key)] ??= []).push(stage);
  return columns.filter(Boolean);
}
