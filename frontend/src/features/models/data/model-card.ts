// 职责: 提供模型目录匹配与基于目录元数据构造 ModelCard 的纯函数。
// 关联文件:
//   frontend/src/features/models/data/providers.schema.ts
//   frontend/src/features/models/data/reasoning-efforts.ts
//   frontend/src/features/models/data/schema.ts
//   frontend/src/features/models/components/models-action-dialog.tsx
//   frontend/src/features/models/components/models-batch-create-dialog.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   cost 字段保留原始 undefined，避免将缺失参考价误填为 0。
import { type ProviderModel, resolveVision } from './providers.schema';
import { deriveReasoningEfforts } from './reasoning-efforts';
import { type CreateModelInput } from './schema';

export function findCatalogModel(models: ProviderModel[], modelId: string): ProviderModel | undefined {
  const trimmed = modelId.trim();
  if (!trimmed) return undefined;

  const exact = models.find((m) => m.id === trimmed);
  if (exact) return exact;

  const lower = trimmed.toLowerCase();
  const matches = models.filter((m) => m.id.toLowerCase() === lower);
  return matches.length === 1 ? matches[0] : undefined;
}

export function buildModelCardFromCatalog(selectedModel: ProviderModel): CreateModelInput['modelCard'] {
  return {
    reasoning: {
      supported: selectedModel.reasoning?.supported || false,
      default: selectedModel.reasoning?.default || false,
    },
    reasoningEfforts: deriveReasoningEfforts(selectedModel.reasoning_options),
    toolCall: selectedModel.tool_call,
    temperature: selectedModel.temperature,
    modalities: {
      input: selectedModel.modalities?.input || [],
      output: selectedModel.modalities?.output || [],
    },
    vision: resolveVision(selectedModel),
    cost: {
      input: selectedModel.cost?.input,
      output: selectedModel.cost?.output,
      cacheRead: selectedModel.cost?.cache_read,
      cacheWrite: selectedModel.cost?.cache_write,
    },
    limit: {
      context: selectedModel.limit?.context || 0,
      output: selectedModel.limit?.output || 0,
    },
    knowledge: selectedModel.knowledge,
    releaseDate: selectedModel.release_date,
    lastUpdated: selectedModel.last_updated,
  };
}
