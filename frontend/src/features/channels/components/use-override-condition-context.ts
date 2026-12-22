// 职责: 为渠道覆写弹窗与模板表单提供项目模型下拉建议及已引用 API Key 的批量名称回显映射。
// 关联文件:
//   frontend/src/features/channels/data/override-api-keys.ts
//   frontend/src/features/channels/utils/override-operations.ts
//   frontend/src/features/channels/components/channels-override-dialog.tsx
//   frontend/src/features/channels/components/channel-override-template-form.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   项目模型查询为轻量可选建议，请求失败或无权限时静默降级为空列表，不影响手动输入。
import { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { OverrideOperation } from '../data/schema';
import { ChannelOverrideAPIKeyItem, useChannelOverrideAPIKeyOptions } from '../data/override-api-keys';
import { collectOperationsAPIKeyIDs } from '../utils/override-operations';

const QUERY_PROJECT_MODEL_IDS = `
  query ChannelOverrideProjectModelIDs($first: Int) {
    models(first: $first) {
      edges {
        node {
          modelID
        }
      }
    }
  }
`;

export function useOverrideProjectModelSuggestions(enabled: boolean): string[] {
  const { data } = useQuery({
    queryKey: ['channelOverrideProjectModelIDs'],
    enabled,
    staleTime: 5 * 60 * 1000,
    retry: false,
    queryFn: async () => {
      try {
        const res = await graphqlRequest<{
          models?: { edges?: Array<{ node?: { modelID?: string } }> };
        }>(QUERY_PROJECT_MODEL_IDS, { first: 500 });
        const ids = (res?.models?.edges || [])
          .map((edge) => edge?.node?.modelID?.trim())
          .filter((id): id is string => Boolean(id));
        return Array.from(new Set(ids)).sort((a, b) => a.localeCompare(b));
      } catch {
        return [] as string[];
      }
    },
  });

  return data ?? [];
}

export function useOverrideResolvedAPIKeyMap(
  headerOps: OverrideOperation[] = [],
  bodyOps: OverrideOperation[] = [],
  enabled = true
): Map<number, ChannelOverrideAPIKeyItem> {
  const ids = useMemo(
    () => collectOperationsAPIKeyIDs([...headerOps, ...bodyOps]),
    [headerOps, bodyOps]
  );

  const { data } = useChannelOverrideAPIKeyOptions(
    {
      ids,
      includeArchived: true,
      first: Math.min(200, Math.max(ids.length, 1)),
    },
    { enabled: enabled && ids.length > 0 }
  );

  return useMemo(() => {
    const map = new Map<number, ChannelOverrideAPIKeyItem>();
    data?.forEach((item) => map.set(item.numericID, item));
    return map;
  }, [data]);
}
