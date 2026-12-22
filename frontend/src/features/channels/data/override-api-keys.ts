// 职责: 查询渠道覆写可视化条件所需的跨项目 API Key 选项，并提供 GUID 与数字 ID 互转。
// 关联文件:
//   frontend/src/gql/graphql.ts
//   frontend/src/lib/utils.ts
//   frontend/src/features/channels/components/override-api-key-selector.tsx
//   frontend/src/features/channels/components/override-condition-editor.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   该查询为跨项目全局查询，不传 X-Project-ID，且仅返回安全的名称与项目信息，不含密钥。
//   条件树 api_key_id 持久化为正整数，回显时需转成 APIKey GUID 并设置 includeArchived: true。
import { z } from 'zod';
import { useQuery } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { buildGUID, extractNumberIDAsNumber } from '@/lib/utils';

export const channelOverrideAPIKeyOptionSchema = z.object({
  id: z.string(),
  name: z.string(),
  status: z.string(),
  projectID: z.string(),
  projectName: z.string(),
});

export type ChannelOverrideAPIKeyOption = z.infer<typeof channelOverrideAPIKeyOptionSchema>;

export interface ChannelOverrideAPIKeyItem extends ChannelOverrideAPIKeyOption {
  numericID: number;
}

const QUERY_CHANNEL_OVERRIDE_API_KEY_OPTIONS = `
  query ChannelOverrideAPIKeyOptions(
    $search: String
    $ids: [ID!]
    $includeArchived: Boolean
    $first: Int
  ) {
    channelOverrideAPIKeyOptions(
      search: $search
      ids: $ids
      includeArchived: $includeArchived
      first: $first
    ) {
      id
      name
      status
      projectID
      projectName
    }
  }
`;

export function toAPIKeyNumericID(guid: string): number {
  const id = extractNumberIDAsNumber(guid);
  return Number.isInteger(id) && id > 0 ? id : 0;
}

export function toAPIKeyGUID(numericID: number): string {
  return buildGUID('APIKey', String(numericID));
}

export function normalizeAPIKeyOption(option: ChannelOverrideAPIKeyOption): ChannelOverrideAPIKeyItem {
  return {
    ...option,
    numericID: toAPIKeyNumericID(option.id),
  };
}

export interface UseChannelOverrideAPIKeyOptionsParams {
  search?: string;
  ids?: number[];
  includeArchived?: boolean;
  first?: number;
}

export function useChannelOverrideAPIKeyOptions(
  params?: UseChannelOverrideAPIKeyOptionsParams,
  options?: { enabled?: boolean }
) {
  const normalizedIds = params?.ids
    ? Array.from(new Set(params.ids.filter((id) => Number.isInteger(id) && id > 0)))
        .sort((a, b) => a - b)
        .slice(0, 200)
    : undefined;
  const search = params?.search?.trim() || undefined;
  const includeArchived = params?.includeArchived;
  const first = params?.first ?? 100;

  return useQuery({
    enabled: options?.enabled !== false,
    queryKey: ['channelOverrideAPIKeyOptions', { search, ids: normalizedIds, includeArchived, first }],
    staleTime: 60 * 1000,
    queryFn: async () => {
      const data = await graphqlRequest<{ channelOverrideAPIKeyOptions: ChannelOverrideAPIKeyOption[] }>(
        QUERY_CHANNEL_OVERRIDE_API_KEY_OPTIONS,
        {
          search,
          ids: normalizedIds ? normalizedIds.map(toAPIKeyGUID) : undefined,
          includeArchived,
          first,
        }
      );
      const parsed = z.array(channelOverrideAPIKeyOptionSchema).parse(data?.channelOverrideAPIKeyOptions ?? []);
      return parsed.map(normalizeAPIKeyOption).filter((item) => item.numericID > 0);
    },
  });
}
