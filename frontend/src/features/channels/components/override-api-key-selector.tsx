// 职责: 提供渠道覆写可视化条件的跨项目 API Key 异步搜索选择器（支持单选与多选、归档回显及已删除/无权降级只读标签）。
// 关联文件:
//   frontend/src/features/channels/data/override-api-keys.ts
//   frontend/src/features/channels/components/override-condition-editor.tsx
//   frontend/src/locales/zh-CN/channels.json
//   frontend/src/locales/en/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   单选模式值为正整数 number，多选模式值为 number[]。
//   后端未返回的已有 ID 可能是已删除或无权查看的 Key，必须展示降级标签且绝不能清空原 ID。
import { useMemo, useState } from 'react';
import { Check, ChevronsUpDown, Loader2, X } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from '@/components/ui/command';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { useDebounce } from '@/hooks/use-debounce';
import { cn } from '@/lib/utils';
import { ChannelOverrideAPIKeyItem, useChannelOverrideAPIKeyOptions } from '../data/override-api-keys';

interface OverrideAPIKeySelectorProps {
  mode: 'single' | 'multiple';
  value: number | number[] | undefined;
  onChange: (value: number | number[]) => void;
  resolvedById?: Map<number, ChannelOverrideAPIKeyItem>;
  disabled?: boolean;
  ariaLabel?: string;
  portalContainer?: HTMLElement | null;
}

export function formatAPIKeyOptionLabel(option: ChannelOverrideAPIKeyItem): string {
  return `[${option.projectName}] ${option.name}`;
}

export function OverrideAPIKeySelector({
  mode,
  value,
  onChange,
  resolvedById,
  disabled,
  ariaLabel,
  portalContainer,
}: OverrideAPIKeySelectorProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState('');
  const debouncedSearch = useDebounce(search, 250);

  const selectedIds = useMemo(() => {
    if (mode === 'multiple') {
      if (!Array.isArray(value)) return [];
      return value.filter((id): id is number => typeof id === 'number' && Number.isInteger(id) && id > 0);
    }
    if (typeof value === 'number' && Number.isInteger(value) && value > 0) {
      return [value];
    }
    return [];
  }, [mode, value]);

  // Search query runs when popover opens (or search changes while open)
  const searchQuery = useChannelOverrideAPIKeyOptions(
    {
      search: debouncedSearch,
      first: 100,
    },
    { enabled: open }
  );

  // Backfill query for selected IDs that are not yet in parent map
  const missingIds = useMemo(
    () => selectedIds.filter((id) => !resolvedById?.has(id)),
    [selectedIds, resolvedById]
  );

  const backfillQuery = useChannelOverrideAPIKeyOptions(
    {
      ids: missingIds,
      includeArchived: true,
      first: Math.min(200, Math.max(missingIds.length, 1)),
    },
    { enabled: missingIds.length > 0 }
  );

  const mergedMap = useMemo(() => {
    const map = new Map<number, ChannelOverrideAPIKeyItem>();
    resolvedById?.forEach((item, key) => map.set(key, item));
    backfillQuery.data?.forEach((item) => map.set(item.numericID, item));
    searchQuery.data?.forEach((item) => map.set(item.numericID, item));
    return map;
  }, [resolvedById, backfillQuery.data, searchQuery.data]);

  const isResolvingSelected = missingIds.length > 0 && backfillQuery.isLoading;

  const renderStatusBadge = (status: string) => {
    if (status === 'enabled') return null;
    const statusKey =
      status === 'disabled'
        ? 'channels.dialogs.settings.overrides.conditions.apiKeyStatusDisabled'
        : 'channels.dialogs.settings.overrides.conditions.apiKeyStatusArchived';
    return (
      <Badge variant='outline' className='ml-1.5 h-4 shrink-0 px-1 text-[10px] font-normal'>
        {t(statusKey)}
      </Badge>
    );
  };

  const getDisplayLabel = (id: number) => {
    const found = mergedMap.get(id);
    if (found) {
      return {
        label: formatAPIKeyOptionLabel(found),
        status: found.status,
        unavailable: false,
      };
    }
    if (isResolvingSelected) {
      return {
        label: `API Key #${id}`,
        status: 'enabled',
        unavailable: false,
      };
    }
    return {
      label: t('channels.dialogs.settings.overrides.conditions.apiKeyUnavailable', { id }),
      status: 'unavailable',
      unavailable: true,
    };
  };

  const handleToggle = (numericID: number) => {
    if (mode === 'single') {
      onChange(numericID);
      setOpen(false);
      return;
    }
    const exists = selectedIds.includes(numericID);
    const next = exists ? selectedIds.filter((id) => id !== numericID) : [...selectedIds, numericID];
    onChange(next);
  };

  const handleRemoveMulti = (e: React.MouseEvent, numericID: number) => {
    e.stopPropagation();
    e.preventDefault();
    if (disabled) return;
    onChange(selectedIds.filter((id) => id !== numericID));
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          type='button'
          variant='outline'
          role='combobox'
          aria-expanded={open}
          aria-label={ariaLabel}
          disabled={disabled}
          className={cn(
            'min-h-9 h-auto w-full justify-between px-2.5 py-1.5 text-left text-xs font-normal',
            selectedIds.length === 0 && 'text-muted-foreground'
          )}
        >
          <div className='flex min-w-0 flex-1 flex-wrap items-center gap-1'>
            {selectedIds.length === 0 ? (
              <span className='truncate'>
                {mode === 'multiple'
                  ? t('channels.dialogs.settings.overrides.conditions.placeholders.api_key_id_multi')
                  : t('channels.dialogs.settings.overrides.conditions.placeholders.api_key_id')}
              </span>
            ) : mode === 'single' ? (
              (() => {
                const info = getDisplayLabel(selectedIds[0]);
                return (
                  <span className={cn('flex min-w-0 items-center truncate', info.unavailable && 'text-muted-foreground italic')}>
                    <span className='truncate'>{info.label}</span>
                    {!info.unavailable && renderStatusBadge(info.status)}
                  </span>
                );
              })()
            ) : (
              selectedIds.map((id) => {
                const info = getDisplayLabel(id);
                return (
                  <Badge
                    key={id}
                    variant={info.unavailable ? 'outline' : 'secondary'}
                    className={cn(
                      'max-w-full gap-1 pr-1 font-normal text-[11px]',
                      info.unavailable && 'text-muted-foreground border-dashed'
                    )}
                  >
                    <span className='truncate'>{info.label}</span>
                    {!info.unavailable && info.status !== 'enabled' ? (
                      <span className='text-muted-foreground text-[10px]'>
                        (
                        {t(
                          info.status === 'disabled'
                            ? 'channels.dialogs.settings.overrides.conditions.apiKeyStatusDisabled'
                            : 'channels.dialogs.settings.overrides.conditions.apiKeyStatusArchived'
                        )}
                        )
                      </span>
                    ) : null}
                    {!disabled ? (
                      <span
                        role='button'
                        tabIndex={0}
                        aria-label={t('common.buttons.remove')}
                        onMouseDown={(e) => handleRemoveMulti(e, id)}
                        onClick={(e) => handleRemoveMulti(e, id)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.stopPropagation();
                            e.preventDefault();
                            onChange(selectedIds.filter((item) => item !== id));
                          }
                        }}
                        className='hover:bg-muted-foreground/20 rounded-xs p-0.5'
                      >
                        <X className='h-3 w-3' />
                      </span>
                    ) : null}
                  </Badge>
                );
              })
            )}
          </div>
          <ChevronsUpDown className='ml-1.5 h-3.5 w-3.5 shrink-0 opacity-50' />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align='start'
        sideOffset={4}
        container={portalContainer}
        className='w-[320px] max-w-[90vw] p-0'
      >
        <Command shouldFilter={false}>
          <CommandInput
            value={search}
            onValueChange={setSearch}
            placeholder={t('channels.dialogs.settings.overrides.conditions.apiKeySearchPlaceholder')}
          />
          <CommandList className='max-h-60'>
            {searchQuery.isLoading ? (
              <div className='text-muted-foreground flex items-center justify-center gap-2 py-4 text-xs'>
                <Loader2 className='h-3.5 w-3.5 animate-spin' />
                <span>{t('common.loading')}</span>
              </div>
            ) : (
              <>
                <CommandEmpty>{t('channels.dialogs.settings.overrides.conditions.apiKeyEmpty')}</CommandEmpty>
                <CommandGroup>
                  {(searchQuery.data || []).map((option) => {
                    const isSelected = selectedIds.includes(option.numericID);
                    return (
                      <CommandItem
                        key={option.id}
                        value={String(option.numericID)}
                        onSelect={() => handleToggle(option.numericID)}
                        className='flex items-center gap-2 text-xs'
                      >
                        <Check className={cn('h-3.5 w-3.5 shrink-0', isSelected ? 'opacity-100' : 'opacity-0')} />
                        <span className='min-w-0 flex-1 truncate'>{formatAPIKeyOptionLabel(option)}</span>
                        {renderStatusBadge(option.status)}
                      </CommandItem>
                    );
                  })}
                </CommandGroup>
              </>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
