// 职责: 提供渠道覆写操作的折叠式条件编辑器，支持可视化条件与高级 Go Template 双模式互斥切换及人类可读摘要。
// 关联文件:
//   frontend/src/components/filter-builder.tsx
//   frontend/src/features/channels/components/override-api-key-selector.tsx
//   frontend/src/features/channels/components/suggest-combobox-input.tsx
//   frontend/src/features/channels/data/override-presets.ts
//   frontend/src/features/channels/utils/override-operations.ts
//   frontend/src/locales/zh-CN/channels.json
//   frontend/src/locales/en/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   when（可视化条件）与 condition（高级模板）严格互斥，切换模式且当前模式有内容时必须确认后清空另一侧。
//   无条件时 when 提交为 undefined，不可提交空 group。
import { useEffect, useMemo, useState } from 'react';
import { ChevronDown, ChevronUp, Code2, Filter } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import type { TFunction } from 'i18next';
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import {
  FilterBuilder,
  type FilterBuilderCondition,
  type FilterBuilderConditionValue,
  type FilterBuilderField,
  type FilterBuilderGroupListValue,
} from '@/components/filter-builder';
import { cn } from '@/lib/utils';
import { ChannelOverrideAPIKeyItem } from '../data/override-api-keys';
import {
  REASONING_EFFORT_SUGGESTIONS,
  REQUEST_FORMAT_OPTIONS,
  REQUEST_HEADER_CONDITION_SUGGESTIONS,
} from '../data/override-presets';
import { OverrideFilterCondition, OverrideOperation } from '../data/schema';
import {
  REQUEST_HEADER_FIELD_PREFIX,
  hasNonEmptyWhen,
  isSensitiveRequestHeader,
} from '../utils/override-operations';
import { OverrideAPIKeySelector, formatAPIKeyOptionLabel } from './override-api-key-selector';
import { SuggestComboboxInput } from './suggest-combobox-input';

type ConditionMode = 'visual' | 'template';

const DEFAULT_GROUP: FilterBuilderCondition = {
  type: 'group',
  logic: 'and',
  conditions: [],
};

function normalizeConditionForBuilder(node: OverrideFilterCondition): FilterBuilderCondition {
  if (node.type === 'group') {
    return {
      type: 'group',
      logic: node.logic === 'or' ? 'or' : 'and',
      conditions: (node.conditions || []).map(normalizeConditionForBuilder),
    };
  }
  return node as FilterBuilderCondition;
}

function toGroupListValue(when?: OverrideFilterCondition | null): FilterBuilderGroupListValue {
  if (!when) {
    return { groups: [DEFAULT_GROUP] };
  }
  if (when.type === 'group') {
    return {
      groups: [normalizeConditionForBuilder(when)],
    };
  }
  return {
    groups: [
      {
        type: 'group',
        logic: 'and',
        conditions: [when as FilterBuilderCondition],
      },
    ],
  };
}

function hasNestedGroup(when?: OverrideFilterCondition | null): boolean {
  if (!when || when.type !== 'group') {
    return false;
  }
  return (when.conditions || []).some((child) => child.type === 'group');
}

function pruneEmptyConditionGroups(node: FilterBuilderCondition): OverrideFilterCondition | null {
  if (node.type === 'group') {
    const cleanedChildren = (node.conditions || [])
      .map(pruneEmptyConditionGroups)
      .filter((child): child is OverrideFilterCondition => child !== null);
    if (cleanedChildren.length === 0) {
      return null;
    }
    return {
      type: 'group',
      logic: node.logic === 'or' ? 'or' : 'and',
      conditions: cleanedChildren,
    };
  }
  return node as OverrideFilterCondition;
}

function fromGroupListValue(value: FilterBuilderGroupListValue): OverrideFilterCondition | undefined {
  const firstGroup = value.groups?.[0];
  if (!firstGroup) {
    return undefined;
  }
  return pruneEmptyConditionGroups(firstGroup) ?? undefined;
}

function transformAPIKeyValueOnOperatorChange(
  prevValue: FilterBuilderConditionValue | undefined,
  _prevOperator: string | undefined,
  nextOperator: string
): FilterBuilderConditionValue {
  const nextIsMulti = nextOperator === 'in' || nextOperator === 'not_in';
  if (nextIsMulti) {
    if (Array.isArray(prevValue)) {
      return prevValue.filter((v): v is number => typeof v === 'number' && Number.isInteger(v) && v > 0);
    }
    if (typeof prevValue === 'number' && Number.isInteger(prevValue) && prevValue > 0) {
      return [prevValue];
    }
    return [];
  }

  if (Array.isArray(prevValue)) {
    const first = prevValue.find((v): v is number => typeof v === 'number' && Number.isInteger(v) && v > 0);
    return first ?? '';
  }
  if (typeof prevValue === 'number' && Number.isInteger(prevValue) && prevValue > 0) {
    return prevValue;
  }
  return '';
}

function summarizeConditionLeaf(
  t: TFunction,
  leaf: OverrideFilterCondition,
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>
): string | null {
  const field = (leaf.field || '').trim();
  const operator = (leaf.operator || '').trim();
  if (!field || !operator) return null;

  const opLabel = t(`channels.dialogs.settings.overrides.conditions.summaryOperators.${operator}`, {
    defaultValue: operator,
  });

  if (field.startsWith(REQUEST_HEADER_FIELD_PREFIX)) {
    const headerName = field.slice(REQUEST_HEADER_FIELD_PREFIX.length).trim();
    const fieldLabel = headerName
      ? `${t('channels.dialogs.settings.overrides.conditions.fields.request_header')}.${headerName}`
      : t('channels.dialogs.settings.overrides.conditions.fields.request_header');
    const val = typeof leaf.value === 'string' && leaf.value.trim() ? leaf.value.trim() : '…';
    return `${fieldLabel} ${opLabel} ${val}`;
  }

  const fieldLabel = t(`channels.dialogs.settings.overrides.conditions.fields.${field}`, {
    defaultValue: field,
  });

  if (field === 'api_key_id') {
    const formatId = (id: number) => {
      const found = apiKeyMap?.get(id);
      return found ? formatAPIKeyOptionLabel(found) : `API Key #${id}`;
    };
    if (Array.isArray(leaf.value)) {
      const ids = leaf.value.filter((v): v is number => typeof v === 'number' && Number.isInteger(v) && v > 0);
      if (ids.length === 0) return `${fieldLabel} ${opLabel} …`;
      const labels = ids.slice(0, 2).map(formatId).join(', ');
      const suffix = ids.length > 2 ? ` +${ids.length - 2}` : '';
      return `${fieldLabel} ${opLabel} ${labels}${suffix}`;
    }
    if (typeof leaf.value === 'number' && Number.isInteger(leaf.value) && leaf.value > 0) {
      return `${fieldLabel} ${opLabel} ${formatId(leaf.value)}`;
    }
    return `${fieldLabel} ${opLabel} …`;
  }

  if (field === 'stream') {
    const boolLabel =
      leaf.value === true
        ? t('channels.dialogs.settings.overrides.conditions.boolean.true')
        : t('channels.dialogs.settings.overrides.conditions.boolean.false');
    return `${fieldLabel} ${opLabel} ${boolLabel}`;
  }

  if (field === 'request_format' && typeof leaf.value === 'string' && leaf.value) {
    const formatLabel = t(`models.dialogs.association.conditions.formatOptions.${leaf.value}`, {
      defaultValue: leaf.value,
    });
    return `${fieldLabel} ${opLabel} ${formatLabel}`;
  }

  const val = typeof leaf.value === 'string' && leaf.value.trim() ? leaf.value.trim() : '…';
  return `${fieldLabel} ${opLabel} ${val}`;
}

function summarizeConditionNode(
  t: TFunction,
  node: OverrideFilterCondition,
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>,
  isNestedGroup = false
): { text: string; count: number } | null {
  if (node.type === 'group') {
    const childSummaries = (node.conditions || [])
      .map((child) => summarizeConditionNode(t, child, apiKeyMap, true))
      .filter((item): item is { text: string; count: number } => item !== null);
    if (childSummaries.length === 0) {
      return null;
    }
    const joinWord =
      node.logic === 'or'
        ? t('channels.dialogs.settings.overrides.conditions.summaryJoinOr')
        : t('channels.dialogs.settings.overrides.conditions.summaryJoinAnd');
    const joined = childSummaries.map((item) => item.text).join(` ${joinWord} `);
    const count = childSummaries.reduce((total, item) => total + item.count, 0);
    return {
      text: isNestedGroup ? `(${joined})` : joined,
      count,
    };
  }

  const leafText = summarizeConditionLeaf(t, node, apiKeyMap);
  if (!leafText) return null;
  return { text: leafText, count: 1 };
}

export function buildOverrideConditionSummary(
  t: TFunction,
  when?: OverrideFilterCondition | null,
  condition?: string,
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>
): { kind: 'none' | 'visual' | 'template'; text: string; count?: number } {
  if (hasNonEmptyWhen(when) && when) {
    const summarized = summarizeConditionNode(t, when, apiKeyMap, false);
    if (summarized) {
      return {
        kind: 'visual',
        text: summarized.text,
        count: summarized.count,
      };
    }
  }

  if (condition && condition.trim()) {
    return {
      kind: 'template',
      text: t('channels.dialogs.settings.overrides.conditions.templateSummary'),
    };
  }

  return { kind: 'none', text: '' };
}

function hasSensitiveRequestHeader(when?: OverrideFilterCondition | null): boolean {
  if (!when) return false;
  if (when.type === 'group') {
    return (when.conditions || []).some(hasSensitiveRequestHeader);
  }
  const field = (when.field || '').trim();
  if (!field.startsWith(REQUEST_HEADER_FIELD_PREFIX)) return false;
  const headerName = field.slice(REQUEST_HEADER_FIELD_PREFIX.length).trim();
  return isSensitiveRequestHeader(headerName);
}

export interface OverrideConditionEditorProps {
  op: OverrideOperation;
  onUpdate: (data: Partial<OverrideOperation>) => void;
  testIdPrefix: string;
  upstreamModels?: string[];
  projectModels?: string[];
  apiKeyMap?: Map<number, ChannelOverrideAPIKeyItem>;
  portalContainer?: HTMLElement | null;
}

export function OverrideConditionEditor({
  op,
  onUpdate,
  testIdPrefix,
  upstreamModels = [],
  projectModels = [],
  apiKeyMap,
  portalContainer,
}: OverrideConditionEditorProps) {
  const { t } = useTranslation();
  const initialMode: ConditionMode = !hasNonEmptyWhen(op.when) && Boolean(op.condition?.trim()) ? 'template' : 'visual';
  const [expanded, setExpanded] = useState(false);
  const [mode, setMode] = useState<ConditionMode>(initialMode);
  const [pendingSwitchMode, setPendingSwitchMode] = useState<ConditionMode | null>(null);

  // Sync mode when an existing operation is loaded/replaced (e.g., template applied or dialog reopened)
  useEffect(() => {
    if (hasNonEmptyWhen(op.when)) {
      setMode('visual');
    } else if (op.condition?.trim()) {
      setMode('template');
    }
  }, [op.when, op.condition]);

  const summary = useMemo(
    () => buildOverrideConditionSummary(t, op.when, op.condition, apiKeyMap),
    [t, op.when, op.condition, apiKeyMap]
  );

  const projectModelSuggestions = useMemo(
    () => projectModels.map((modelId) => ({ value: modelId })),
    [projectModels]
  );

  const upstreamModelSuggestions = useMemo(
    () => upstreamModels.map((modelId) => ({ value: modelId })),
    [upstreamModels]
  );

  const reasoningEffortSuggestions = useMemo(
    () => REASONING_EFFORT_SUGGESTIONS.map((item) => ({ value: item })),
    []
  );

  const fields = useMemo<FilterBuilderField[]>(() => {
    const stringModelOperators = [
      { value: 'eq', label: t('channels.dialogs.settings.overrides.conditions.operators.eq') },
      { value: 'ne', label: t('channels.dialogs.settings.overrides.conditions.operators.ne') },
      { value: 'contains', label: t('channels.dialogs.settings.overrides.conditions.operators.contains') },
      { value: 'not_contains', label: t('channels.dialogs.settings.overrides.conditions.operators.not_contains') },
      { value: 'start_with', label: t('channels.dialogs.settings.overrides.conditions.operators.start_with') },
      { value: 'end_with', label: t('channels.dialogs.settings.overrides.conditions.operators.end_with') },
      { value: 'regex', label: t('channels.dialogs.settings.overrides.conditions.operators.regex') },
      { value: 'not_regex', label: t('channels.dialogs.settings.overrides.conditions.operators.not_regex') },
    ];

    const equalityOperators = [
      { value: 'eq', label: t('channels.dialogs.settings.overrides.conditions.operators.eq') },
      { value: 'ne', label: t('channels.dialogs.settings.overrides.conditions.operators.ne') },
    ];

    return [
      {
        value: 'api_key_id',
        label: t('channels.dialogs.settings.overrides.conditions.fields.api_key_id'),
        description: t('channels.dialogs.settings.overrides.conditions.descriptions.api_key_id'),
        type: 'number',
        operators: [
          ...equalityOperators,
          { value: 'in', label: t('channels.dialogs.settings.overrides.conditions.operators.in') },
          { value: 'not_in', label: t('channels.dialogs.settings.overrides.conditions.operators.not_in') },
        ],
        defaultValue: (operator) => (operator === 'in' || operator === 'not_in' ? [] : ''),
        transformValueOnOperatorChange: transformAPIKeyValueOnOperatorChange,
        renderValue: ({ operator, value, onChange, disabled, ariaLabel }) => (
          <OverrideAPIKeySelector
            mode={operator === 'in' || operator === 'not_in' ? 'multiple' : 'single'}
            value={
              typeof value === 'number' || (Array.isArray(value) && value.every((v) => typeof v === 'number'))
                ? (value as number | number[])
                : undefined
            }
            onChange={onChange}
            resolvedById={apiKeyMap}
            disabled={disabled}
            ariaLabel={ariaLabel}
            portalContainer={portalContainer}
          />
        ),
      },
      {
        value: 'request_model',
        label: t('channels.dialogs.settings.overrides.conditions.fields.request_model'),
        description: t('channels.dialogs.settings.overrides.conditions.descriptions.request_model'),
        placeholder: t('channels.dialogs.settings.overrides.conditions.placeholders.request_model'),
        type: 'string',
        operators: stringModelOperators,
        renderValue: ({ value, onChange, disabled, placeholder, ariaLabel, invalid }) => (
          <SuggestComboboxInput
            value={typeof value === 'string' ? value : ''}
            onChange={onChange}
            suggestions={projectModelSuggestions}
            placeholder={placeholder}
            disabled={disabled}
            ariaLabel={ariaLabel}
            ariaInvalid={invalid}
            inputClassName='h-9 font-mono text-xs'
            portalContainer={portalContainer}
          />
        ),
      },
      {
        value: 'model',
        label: t('channels.dialogs.settings.overrides.conditions.fields.model'),
        description: t('channels.dialogs.settings.overrides.conditions.descriptions.model'),
        placeholder: t('channels.dialogs.settings.overrides.conditions.placeholders.model'),
        type: 'string',
        operators: stringModelOperators,
        renderValue: ({ value, onChange, disabled, placeholder, ariaLabel, invalid }) => (
          <SuggestComboboxInput
            value={typeof value === 'string' ? value : ''}
            onChange={onChange}
            suggestions={upstreamModelSuggestions}
            placeholder={placeholder}
            disabled={disabled}
            ariaLabel={ariaLabel}
            ariaInvalid={invalid}
            inputClassName='h-9 font-mono text-xs'
            portalContainer={portalContainer}
          />
        ),
      },
      {
        value: 'reasoning_effort',
        label: t('channels.dialogs.settings.overrides.conditions.fields.reasoning_effort'),
        placeholder: t('channels.dialogs.settings.overrides.conditions.placeholders.reasoning_effort'),
        type: 'string',
        operators: equalityOperators,
        renderValue: ({ value, onChange, disabled, placeholder, ariaLabel }) => (
          <SuggestComboboxInput
            value={typeof value === 'string' ? value : ''}
            onChange={onChange}
            suggestions={reasoningEffortSuggestions}
            placeholder={placeholder}
            disabled={disabled}
            ariaLabel={ariaLabel}
            inputClassName='h-9 font-mono text-xs'
            portalContainer={portalContainer}
          />
        ),
      },
      {
        value: 'stream',
        label: t('channels.dialogs.settings.overrides.conditions.fields.stream'),
        type: 'boolean',
        operators: equalityOperators,
        booleanLabels: {
          trueLabel: t('channels.dialogs.settings.overrides.conditions.boolean.true'),
          falseLabel: t('channels.dialogs.settings.overrides.conditions.boolean.false'),
        },
      },
      {
        value: 'request_format',
        label: t('channels.dialogs.settings.overrides.conditions.fields.request_format'),
        placeholder: t('channels.dialogs.settings.overrides.conditions.placeholders.request_format'),
        type: 'string',
        operators: equalityOperators,
        options: REQUEST_FORMAT_OPTIONS.map((format) => ({
          value: format,
          label: t(`models.dialogs.association.conditions.formatOptions.${format}`, { defaultValue: format }),
        })),
      },
      {
        value: 'request_header',
        label: t('channels.dialogs.settings.overrides.conditions.fields.request_header'),
        placeholder: t('channels.dialogs.settings.overrides.conditions.placeholders.request_header'),
        type: 'string',
        operators: [
          ...equalityOperators,
          { value: 'contains', label: t('channels.dialogs.settings.overrides.conditions.operators.contains') },
          { value: 'not_contains', label: t('channels.dialogs.settings.overrides.conditions.operators.not_contains') },
          { value: 'start_with', label: t('channels.dialogs.settings.overrides.conditions.operators.start_with') },
          { value: 'end_with', label: t('channels.dialogs.settings.overrides.conditions.operators.end_with') },
        ],
        subField: {
          label: t('channels.dialogs.settings.overrides.conditions.subFields.request_header.label'),
          placeholder: t('channels.dialogs.settings.overrides.conditions.subFields.request_header.placeholder'),
          separator: '.',
          allowCustom: true,
          suggestions: REQUEST_HEADER_CONDITION_SUGGESTIONS.map((name) => ({ value: name, label: name })),
        },
      },
    ];
  }, [t, apiKeyMap, portalContainer, projectModelSuggestions, upstreamModelSuggestions, reasoningEffortSuggestions]);

  const handleRequestModeSwitch = (targetMode: ConditionMode) => {
    if (targetMode === mode) return;
    const currentHasData =
      mode === 'visual' ? hasNonEmptyWhen(op.when) : Boolean(op.condition?.trim());
    if (currentHasData) {
      setPendingSwitchMode(targetMode);
      return;
    }
    applyModeSwitch(targetMode);
  };

  const applyModeSwitch = (targetMode: ConditionMode) => {
    if (targetMode === 'visual') {
      onUpdate({ condition: undefined });
    } else {
      onUpdate({ when: undefined });
    }
    setMode(targetMode);
    setPendingSwitchMode(null);
  };

  const sensitiveHeaderWarning = useMemo(() => hasSensitiveRequestHeader(op.when), [op.when]);
  const nestedGroupEnabled = useMemo(() => hasNestedGroup(op.when), [op.when]);

  return (
    <div className='border-t pt-2.5'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <Button
          type='button'
          variant='ghost'
          size='sm'
          data-testid={`${testIdPrefix}-condition-toggle`}
          className={cn(
            'h-7 max-w-full justify-start gap-1.5 px-1.5 text-xs',
            summary.kind === 'none' ? 'text-muted-foreground' : 'text-foreground'
          )}
          onClick={() => setExpanded((prev) => !prev)}
        >
          {expanded ? <ChevronUp className='h-3.5 w-3.5 shrink-0' /> : <ChevronDown className='h-3.5 w-3.5 shrink-0' />}
          <span className='shrink-0 font-medium'>
            {t('channels.dialogs.settings.overrides.conditions.triggerLabel')}
          </span>
          {summary.kind === 'visual' ? (
            <Badge variant='secondary' className='max-w-[460px] truncate font-normal text-[11px]'>
              <Filter className='mr-1 h-3 w-3 shrink-0 opacity-70' />
              <span className='truncate'>{summary.text}</span>
            </Badge>
          ) : summary.kind === 'template' ? (
            <Badge variant='outline' className='font-normal text-[11px]'>
              <Code2 className='mr-1 h-3 w-3 shrink-0 opacity-70' />
              {summary.text}
            </Badge>
          ) : (
            <span className='text-muted-foreground/80 text-[11px]'>
              {t('channels.dialogs.settings.overrides.conditions.alwaysApply')}
            </span>
          )}
        </Button>

        {expanded && (
          <div
            role='tablist'
            aria-label={t('channels.dialogs.settings.overrides.conditions.modeLabel')}
            className='bg-muted inline-flex items-center rounded-md p-0.5 text-xs'
          >
            <button
              type='button'
              role='tab'
              aria-selected={mode === 'visual'}
              data-testid={`${testIdPrefix}-mode-visual`}
              onClick={() => handleRequestModeSwitch('visual')}
              className={cn(
                'inline-flex items-center gap-1 rounded-xs px-2.5 py-1 text-xs font-medium transition-colors',
                mode === 'visual'
                  ? 'bg-background text-foreground shadow-xs'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              <Filter className='h-3 w-3' />
              {t('channels.dialogs.settings.overrides.conditions.modeVisual')}
            </button>
            <button
              type='button'
              role='tab'
              aria-selected={mode === 'template'}
              data-testid={`${testIdPrefix}-mode-template`}
              onClick={() => handleRequestModeSwitch('template')}
              className={cn(
                'inline-flex items-center gap-1 rounded-xs px-2.5 py-1 text-xs font-medium transition-colors',
                mode === 'template'
                  ? 'bg-background text-foreground shadow-xs'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              <Code2 className='h-3 w-3' />
              {t('channels.dialogs.settings.overrides.conditions.modeTemplate')}
            </button>
          </div>
        )}
      </div>

      {expanded && (
        <div className='mt-2.5 space-y-2'>
          {mode === 'visual' ? (
            <>
              <FilterBuilder
                compact
                singleGroup
                hideGroupHeaderLabel
                allowNestedGroups={nestedGroupEnabled}
                maxDepth={nestedGroupEnabled ? 2 : 1}
                maxConditionsPerGroup={5}
                fields={fields}
                value={toGroupListValue(op.when)}
                onChange={(nextGroupList) => {
                  const nextWhen = fromGroupListValue(nextGroupList);
                  onUpdate({ when: nextWhen, condition: undefined });
                }}
                logicLabel={t('channels.dialogs.settings.overrides.conditions.logicLabel')}
                logicOptions={[
                  { value: 'and', label: t('channels.dialogs.settings.overrides.conditions.logicAnd') },
                  { value: 'or', label: t('channels.dialogs.settings.overrides.conditions.logicOr') },
                ]}
                fieldLabel={t('channels.dialogs.settings.overrides.conditions.fieldLabel')}
                operatorLabel={t('channels.dialogs.settings.overrides.conditions.operatorLabel')}
                valueLabel={t('channels.dialogs.settings.overrides.conditions.valueLabel')}
                addLabel={t('channels.dialogs.settings.overrides.conditions.addCondition')}
                emptyLabel={t('channels.dialogs.settings.overrides.conditions.emptyConditions')}
                invalidRegexLabel={t('channels.dialogs.settings.overrides.conditions.invalidRegex')}
              />
              {sensitiveHeaderWarning && (
                <p className='text-destructive text-xs' role='alert'>
                  {t('channels.dialogs.settings.overrides.headers.sensitiveWarning')}
                </p>
              )}
            </>
          ) : (
            <Input
              data-testid={`${testIdPrefix}-condition`}
              className='h-9 font-mono text-xs'
              placeholder={t('channels.dialogs.settings.overrides.body.conditionPlaceholder')}
              value={op.condition || ''}
              onChange={(e) => onUpdate({ condition: e.target.value, when: undefined })}
            />
          )}
        </div>
      )}

      <AlertDialog open={pendingSwitchMode !== null} onOpenChange={(open) => !open && setPendingSwitchMode(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('channels.dialogs.settings.overrides.conditions.switchConfirmTitle')}</AlertDialogTitle>
            <AlertDialogDescription>
              {pendingSwitchMode === 'template'
                ? t('channels.dialogs.settings.overrides.conditions.switchToTemplateDescription')
                : t('channels.dialogs.settings.overrides.conditions.switchToVisualDescription')}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('common.buttons.cancel')}</AlertDialogCancel>
            <AlertDialogAction onClick={() => pendingSwitchMode && applyModeSwitch(pendingSwitchMode)}>
              {t('channels.dialogs.settings.overrides.conditions.switchConfirmAction')}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
