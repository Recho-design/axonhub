// 职责: 提供请求体和请求头覆写操作的单行表单编辑器，集成参数预设下拉、常用值快捷点选、操作分组及条件编辑器。
// 关联文件:
//   frontend/src/features/channels/components/override-condition-editor.tsx
//   frontend/src/features/channels/components/suggest-combobox-input.tsx
//   frontend/src/features/channels/data/override-presets.ts
//   frontend/src/features/channels/utils/override-operations.ts
//   frontend/src/locales/zh-CN/channels.json
//   frontend/src/locales/en/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   在 Dialog 内渲染时需透传 portalContainer，确保 Combobox 与条件弹窗内下拉正常滚动和定位。
import { useMemo } from 'react';
import { useWatch, Control } from 'react-hook-form';
import { Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { ChannelOverrideAPIKeyItem } from '../data/override-api-keys';
import { BODY_PATH_PRESETS, BODY_QUICK_VALUES_BY_PATH, HEADER_KEY_PRESETS } from '../data/override-presets';
import { OverrideOperation } from '../data/schema';
import {
  ARRAY_BODY_OP_TYPES,
  AUTH_HEADER_KEYS,
  COMMON_BODY_OP_TYPES,
  HEADER_OP_TYPES,
  OP_LABELS,
  OverrideFormValues,
  OpType,
  isArrayInsertOp,
  isArrayOp,
  parseValueForDisplay,
} from '../utils/override-operations';
import { OverrideConditionEditor } from './override-condition-editor';
import { SuggestComboboxInput } from './suggest-combobox-input';

interface OperationRowProps {
  index: number;
  control: Control<OverrideFormValues>;
  fieldName: 'bodyOverrideOperations' | 'headerOverrideOperations';
  onUpdate: (index: number, data: Partial<OverrideOperation>) => void;
  onRemove: (index: number) => void;
  upstreamModels?: string[];
  projectModels?: string[];
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>;
  portalContainer?: HTMLElement | null;
}

export function OperationRow({
  index,
  control,
  fieldName,
  onUpdate,
  onRemove,
  upstreamModels,
  projectModels,
  apiKeyMap,
  portalContainer,
}: OperationRowProps) {
  const { t } = useTranslation();
  const field = useWatch({ control, name: `${fieldName}.${index}` }) as OverrideOperation;

  const bodyPathSuggestions = useMemo(
    () =>
      BODY_PATH_PRESETS.map((preset) => ({
        value: preset.value,
        description: t(preset.descKey),
      })),
    [t]
  );

  if (!field) return null;

  const arrayOp = isArrayOp(field.op);
  const arrayInsertOp = isArrayInsertOp(field.op);
  const needsPathOnly = field.op === 'set' || field.op === 'set_if_absent' || field.op === 'delete' || arrayOp;
  const needsFromTo = field.op === 'rename' || field.op === 'copy';
  const needsValue = field.op === 'set' || field.op === 'set_if_absent' || arrayInsertOp;
  const needsIndex = field.op === 'array_insert';
  const needsMatch = field.op === 'array_remove';

  const normalizedPath = (field.path || '').trim();
  const quickValues = !arrayInsertOp ? BODY_QUICK_VALUES_BY_PATH[normalizedPath] : undefined;
  const displayValue = parseValueForDisplay(field.value);

  return (
    <div className='bg-card space-y-3 rounded-lg border p-3.5'>
      <div className='flex flex-col gap-3 sm:flex-row sm:items-end'>
        <div className='sm:w-40'>
          <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.op')}</Label>
          <Select value={field.op} onValueChange={(v) => onUpdate(index, { op: v as OpType })}>
            <SelectTrigger data-testid={`op-type-${index}`} className='mt-1 h-9 w-full'>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectLabel>{t('channels.dialogs.settings.overrides.body.opGroupCommon')}</SelectLabel>
                {COMMON_BODY_OP_TYPES.map((opType) => (
                  <SelectItem key={opType} value={opType}>
                    {t(OP_LABELS[opType])}
                  </SelectItem>
                ))}
              </SelectGroup>
              <SelectSeparator />
              <SelectGroup>
                <SelectLabel>{t('channels.dialogs.settings.overrides.body.opGroupArray')}</SelectLabel>
                {ARRAY_BODY_OP_TYPES.map((opType) => (
                  <SelectItem key={opType} value={opType}>
                    {t(OP_LABELS[opType])}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </div>

        {needsPathOnly && (
          <div className='min-w-0 flex-1'>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.path')}</Label>
            <SuggestComboboxInput
              dataTestId={`op-path-${index}`}
              className='mt-1'
              inputClassName='h-9 font-mono text-xs'
              placeholder={t(
                arrayOp
                  ? 'channels.dialogs.settings.overrides.body.arrayPathPlaceholder'
                  : 'channels.dialogs.settings.overrides.body.pathPlaceholder'
              )}
              value={field.path || ''}
              onChange={(next) => onUpdate(index, { path: next })}
              suggestions={arrayOp ? [] : bodyPathSuggestions}
              ariaLabel={t('channels.dialogs.settings.overrides.body.path')}
              portalContainer={portalContainer}
            />
          </div>
        )}

        {needsFromTo && (
          <>
            <div className='min-w-0 flex-1'>
              <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.from')}</Label>
              <SuggestComboboxInput
                dataTestId={`op-from-${index}`}
                className='mt-1'
                inputClassName='h-9 font-mono text-xs'
                placeholder={t('channels.dialogs.settings.overrides.body.fromPlaceholder')}
                value={field.from || ''}
                onChange={(next) => onUpdate(index, { from: next })}
                suggestions={bodyPathSuggestions}
                ariaLabel={t('channels.dialogs.settings.overrides.body.from')}
                portalContainer={portalContainer}
              />
            </div>
            <div className='min-w-0 flex-1'>
              <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.to')}</Label>
              <SuggestComboboxInput
                dataTestId={`op-to-${index}`}
                className='mt-1'
                inputClassName='h-9 font-mono text-xs'
                placeholder={t('channels.dialogs.settings.overrides.body.toPlaceholder')}
                value={field.to || ''}
                onChange={(next) => onUpdate(index, { to: next })}
                suggestions={bodyPathSuggestions}
                ariaLabel={t('channels.dialogs.settings.overrides.body.to')}
                portalContainer={portalContainer}
              />
            </div>
          </>
        )}

        {needsIndex && (
          <div className='w-28'>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.arrayIndex')}</Label>
            <Input
              data-testid={`op-index-${index}`}
              type='number'
              className='mt-1 h-9 font-mono text-xs'
              placeholder={t('channels.dialogs.settings.overrides.body.arrayIndexPlaceholder')}
              value={typeof field.index === 'number' ? String(field.index) : ''}
              onChange={(e) => {
                const raw = e.target.value;
                if (raw === '' || raw === '-') {
                  onUpdate(index, { index: undefined });
                  return;
                }
                const parsed = Number(raw);
                if (!Number.isNaN(parsed) && Number.isFinite(parsed)) {
                  onUpdate(index, { index: Math.trunc(parsed) });
                }
              }}
            />
          </div>
        )}

        <div className='shrink-0'>
          <Button
            type='button'
            variant='ghost'
            size='icon'
            onClick={() => onRemove(index)}
            className='text-muted-foreground hover:text-destructive h-9 w-9'
            title={t('common.buttons.remove')}
            aria-label={t('common.buttons.remove')}
            data-testid={`remove-op-${index}`}
          >
            <Trash2 className='h-4 w-4' />
          </Button>
        </div>
      </div>

      {needsValue && (
        <div>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.value')}</Label>
            {quickValues && quickValues.length > 0 && (
              <div className='flex flex-wrap items-center gap-1'>
                {quickValues.map((option) => {
                  const active = displayValue.trim() === option.value;
                  return (
                    <button
                      key={option.value}
                      type='button'
                      onClick={() => onUpdate(index, { value: option.value })}
                      className={cn(
                        'rounded border px-2 py-0.5 font-mono text-[11px] transition-colors',
                        active
                          ? 'bg-primary text-primary-foreground border-primary'
                          : 'bg-muted/50 text-muted-foreground hover:bg-muted hover:text-foreground border-transparent'
                      )}
                    >
                      {option.label || option.value}
                    </button>
                  );
                })}
              </div>
            )}
          </div>
          <Input
            data-testid={`op-value-${index}`}
            className='mt-1 h-9 font-mono text-xs'
            placeholder={t(
              arrayInsertOp
                ? 'channels.dialogs.settings.overrides.body.arrayValuePlaceholder'
                : 'channels.dialogs.settings.overrides.body.valuePlaceholder'
            )}
            value={displayValue}
            onChange={(e) => onUpdate(index, { value: e.target.value })}
          />
          {arrayInsertOp && (
            <label className='text-muted-foreground mt-2 flex items-center gap-2 text-xs'>
              <input
                type='checkbox'
                data-testid={`op-splat-${index}`}
                checked={field.splat !== false}
                onChange={(e) => onUpdate(index, { splat: e.target.checked })}
              />
              <span>{t('channels.dialogs.settings.overrides.body.arraySplatLabel')}</span>
            </label>
          )}
        </div>
      )}

      {needsMatch && (
        <div className='grid gap-3 sm:grid-cols-2'>
          <div>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.matchPath')}</Label>
            <Input
              data-testid={`op-match-path-${index}`}
              className='mt-1 h-9 font-mono text-xs'
              placeholder={t('channels.dialogs.settings.overrides.body.matchPathPlaceholder')}
              value={field.match?.path || ''}
              onChange={(e) => onUpdate(index, { match: { path: e.target.value, eq: field.match?.eq || '' } })}
            />
          </div>
          <div>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.matchEq')}</Label>
            <Input
              data-testid={`op-match-eq-${index}`}
              className='mt-1 h-9 font-mono text-xs'
              placeholder={t('channels.dialogs.settings.overrides.body.matchEqPlaceholder')}
              value={field.match?.eq || ''}
              onChange={(e) => onUpdate(index, { match: { path: field.match?.path || '', eq: e.target.value } })}
            />
          </div>
        </div>
      )}

      <OverrideConditionEditor
        op={field}
        onUpdate={(data) => onUpdate(index, data)}
        testIdPrefix={`op-${index}`}
        upstreamModels={upstreamModels}
        projectModels={projectModels}
        apiKeyMap={apiKeyMap}
        portalContainer={portalContainer}
      />
    </div>
  );
}

interface HeaderOperationRowProps {
  index: number;
  control: Control<OverrideFormValues>;
  onUpdate: (index: number, data: Partial<OverrideOperation>) => void;
  onRemove: (index: number) => void;
  upstreamModels?: string[];
  projectModels?: string[];
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>;
  portalContainer?: HTMLElement | null;
}

export function HeaderOperationRow({
  index,
  control,
  onUpdate,
  onRemove,
  upstreamModels,
  projectModels,
  apiKeyMap,
  portalContainer,
}: HeaderOperationRowProps) {
  const { t } = useTranslation();
  const field = useWatch({ control, name: `headerOverrideOperations.${index}` }) as OverrideOperation;

  const headerKeySuggestions = useMemo(
    () =>
      HEADER_KEY_PRESETS.map((preset) => ({
        value: preset.value,
        description: t(preset.descKey),
      })),
    [t]
  );

  if (!field) return null;

  const opType = field.op;
  const needsPathOnly = opType === 'set' || opType === 'delete';
  const needsFromTo = opType === 'rename' || opType === 'copy';
  const needsValue = opType === 'set';

  const normalizedKey = (field.path || '').trim().toLowerCase();
  const isAuthHeader = normalizedKey !== '' && AUTH_HEADER_KEYS.includes(normalizedKey);

  return (
    <div className='bg-card space-y-3 rounded-lg border p-3.5'>
      <div className='flex flex-col gap-3 sm:flex-row sm:items-end'>
        <div className='sm:w-36'>
          <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.body.op')}</Label>
          <Select value={opType} onValueChange={(v) => onUpdate(index, { op: v as OpType })}>
            <SelectTrigger data-testid={`header-op-type-${index}`} className='mt-1 h-9 w-full'>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {HEADER_OP_TYPES.map((itemOp) => (
                <SelectItem key={itemOp} value={itemOp}>
                  {t(OP_LABELS[itemOp])}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>

        {needsPathOnly && (
          <div className='min-w-0 flex-1'>
            <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.headers.key')}</Label>
            <SuggestComboboxInput
              dataTestId={`header-op-path-${index}`}
              className='mt-1'
              inputClassName='h-9 font-mono text-xs'
              placeholder={t('channels.dialogs.settings.overrides.headers.keyPlaceholder')}
              value={field.path || ''}
              onChange={(next) => onUpdate(index, { path: next })}
              suggestions={headerKeySuggestions}
              ariaLabel={t('channels.dialogs.settings.overrides.headers.key')}
              portalContainer={portalContainer}
            />
            {isAuthHeader && (
              <p className='text-destructive mt-1 text-xs' role='alert'>
                {t('channels.dialogs.settings.overrides.headers.sensitiveWarning')}
              </p>
            )}
          </div>
        )}

        {needsFromTo && (
          <>
            <div className='min-w-0 flex-1'>
              <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.headers.from')}</Label>
              <SuggestComboboxInput
                dataTestId={`header-op-from-${index}`}
                className='mt-1'
                inputClassName='h-9 font-mono text-xs'
                placeholder={t('channels.dialogs.settings.overrides.headers.fromPlaceholder')}
                value={field.from || ''}
                onChange={(next) => onUpdate(index, { from: next })}
                suggestions={headerKeySuggestions}
                ariaLabel={t('channels.dialogs.settings.overrides.headers.from')}
                portalContainer={portalContainer}
              />
            </div>
            <div className='min-w-0 flex-1'>
              <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.headers.to')}</Label>
              <SuggestComboboxInput
                dataTestId={`header-op-to-${index}`}
                className='mt-1'
                inputClassName='h-9 font-mono text-xs'
                placeholder={t('channels.dialogs.settings.overrides.headers.toPlaceholder')}
                value={field.to || ''}
                onChange={(next) => onUpdate(index, { to: next })}
                suggestions={headerKeySuggestions}
                ariaLabel={t('channels.dialogs.settings.overrides.headers.to')}
                portalContainer={portalContainer}
              />
            </div>
          </>
        )}

        <div className='shrink-0'>
          <Button
            type='button'
            variant='ghost'
            size='icon'
            onClick={() => onRemove(index)}
            className='text-muted-foreground hover:text-destructive h-9 w-9'
            title={t('common.buttons.remove')}
            aria-label={t('common.buttons.remove')}
            data-testid={`remove-header-op-${index}`}
          >
            <Trash2 className='h-4 w-4' />
          </Button>
        </div>
      </div>

      {needsValue && (
        <div>
          <Label className='text-xs font-medium'>{t('channels.dialogs.settings.overrides.headers.value')}</Label>
          <Input
            data-testid={`header-op-value-${index}`}
            className='mt-1 h-9 font-mono text-xs'
            placeholder={t('channels.dialogs.settings.overrides.headers.valuePlaceholder')}
            value={parseValueForDisplay(field.value)}
            onChange={(e) => onUpdate(index, { value: e.target.value })}
          />
        </div>
      )}

      <OverrideConditionEditor
        op={field}
        onUpdate={(data) => onUpdate(index, data)}
        testIdPrefix={`header-op-${index}`}
        upstreamModels={upstreamModels}
        projectModels={projectModels}
        apiKeyMap={apiKeyMap}
        portalContainer={portalContainer}
      />
    </div>
  );
}
