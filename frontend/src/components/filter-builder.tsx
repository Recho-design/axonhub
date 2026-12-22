import type { ReactNode } from 'react';
import { IconPlus, IconTrash } from '@tabler/icons-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { goRegexValidationError } from '@/lib/go-regexp';

export type FilterBuilderFieldType = 'number' | 'string' | 'boolean';

export type FilterBuilderConditionValue = string | number | boolean | number[] | string[];

export type FilterBuilderOperator = {
  label: string;
  value: string;
};

export type FilterBuilderSubField = {
  label: string;
  placeholder?: string;
  // separator joins the field value and the sub-value (e.g. "." -> "request_header.X-Model")
  separator: string;
  suggestions?: Array<{ label: string; value: string }>;
  allowCustom?: boolean;
};

export type FilterBuilderValueRenderContext = {
  condition: FilterBuilderCondition;
  field: FilterBuilderField;
  operator: string;
  value: FilterBuilderConditionValue | undefined;
  onChange: (value: FilterBuilderConditionValue) => void;
  disabled?: boolean;
  placeholder?: string;
  ariaLabel: string;
  invalid?: boolean;
};

export type FilterBuilderField = {
  label: string;
  description?: string;
  operators?: FilterBuilderOperator[];
  options?: Array<{ label: string; value: string }>;
  booleanLabels?: { trueLabel: string; falseLabel: string };
  placeholder?: string;
  type: FilterBuilderFieldType;
  value: string;
  subField?: FilterBuilderSubField;
  defaultValue?: (operator: string) => FilterBuilderConditionValue;
  transformValueOnOperatorChange?: (
    prevValue: FilterBuilderConditionValue | undefined,
    prevOperator: string | undefined,
    nextOperator: string
  ) => FilterBuilderConditionValue;
  renderValue?: (context: FilterBuilderValueRenderContext) => ReactNode;
};

export type FilterBuilderCondition = {
  type: 'condition' | 'group';
  logic?: string;
  conditions?: FilterBuilderCondition[];
  field?: string;
  operator?: string;
  value?: FilterBuilderConditionValue;
};

export type FilterBuilderGroupListValue = {
  groups: FilterBuilderCondition[];
};

type FilterBuilderProps = {
  addLabel: string;
  addGroupLabel?: string;
  className?: string;
  disabled?: boolean;
  emptyLabel?: string;
  fieldLabel: string;
  fields: FilterBuilderField[];
  hideGroupHeaderLabel?: boolean;
  logicLabel?: string;
  logicOptions?: Array<{ label: string; value: string }>;
  maxConditionsPerGroup?: number;
  maxDepth?: number;
  onChange: (value: FilterBuilderGroupListValue) => void;
  operatorLabel: string;
  value: FilterBuilderGroupListValue;
  valueLabel: string;
  allowNestedGroups?: boolean;
  groupJoinLabel?: string;
  singleGroup?: boolean;
  invalidRegexLabel?: string;
  compact?: boolean;
};

const defaultOperatorsByType: Record<FilterBuilderFieldType, FilterBuilderOperator[]> = {
  number: [
    { value: 'eq', label: '=' },
    { value: 'ne', label: '!=' },
    { value: 'lt', label: '<' },
    { value: 'lte', label: '<=' },
    { value: 'gt', label: '>' },
    { value: 'gte', label: '>=' },
  ],
  string: [
    { value: 'eq', label: '=' },
    { value: 'ne', label: '!=' },
  ],
  boolean: [
    { value: 'eq', label: '=' },
    { value: 'ne', label: '!=' },
  ],
};

function getFieldDefinition(fields: FilterBuilderField[], fieldValue?: string) {
  return fields.find((field) => field.value === fieldValue) ?? fields[0];
}

// resolveField maps a stored condition.field (which may include a sub-value suffix,
// e.g. "request_header.X-Model") back to its FilterBuilderField definition.
function resolveField(fields: FilterBuilderField[], conditionField?: string): FilterBuilderField {
  if (!conditionField) {
    return fields[0];
  }

  const exact = fields.find((field) => field.value === conditionField);
  if (exact) {
    return exact;
  }

  const withSub = fields.find((field) => {
    if (!field.subField) {
      return false;
    }
    return conditionField.startsWith(field.value + field.subField.separator);
  });
  if (withSub) {
    return withSub;
  }

  return fields[0];
}

function extractSubValue(field: FilterBuilderField, conditionField?: string): string {
  if (!field.subField || !conditionField) {
    return '';
  }

  const prefix = field.value + field.subField.separator;
  if (conditionField.startsWith(prefix)) {
    return conditionField.slice(prefix.length);
  }

  return '';
}

function buildConditionField(field: FilterBuilderField, subValue: string): string {
  if (field.subField) {
    return field.value + field.subField.separator + subValue;
  }

  return field.value;
}

function getDefaultFieldValue(field: FilterBuilderField, operator: string): FilterBuilderConditionValue {
  if (field.defaultValue) {
    return field.defaultValue(operator);
  }
  return field.type === 'boolean' ? true : '';
}

function buildLeafCondition(fields: FilterBuilderField[]): FilterBuilderCondition | null {
  const firstField = fields[0];
  if (!firstField) {
    return null;
  }

  const operators = firstField.operators && firstField.operators.length > 0 ? firstField.operators : defaultOperatorsByType[firstField.type];
  const firstOperator = operators[0];
  const operatorValue = firstOperator?.value || '';

  return {
    type: 'condition',
    field: buildConditionField(firstField, ''),
    operator: operatorValue,
    value: getDefaultFieldValue(firstField, operatorValue),
  };
}

function buildGroupCondition(): FilterBuilderCondition {
  return {
    type: 'group',
    logic: 'and',
    conditions: [],
  };
}

function normalizeConditionNode(
  node: FilterBuilderCondition,
  depth: number,
  allowNestedGroups: boolean,
  maxDepth: number
) : FilterBuilderCondition[] {
  if (node.type === 'group') {
    const normalizedConditions = (node.conditions || []).flatMap((condition) => normalizeConditionNode(condition, depth + 1, allowNestedGroups, maxDepth));

    if (!allowNestedGroups || depth >= maxDepth) {
      return normalizedConditions;
    }

    return [
      {
        type: 'group',
        logic: node.logic || 'and',
        conditions: normalizedConditions,
      },
    ];
  }

  return [
    {
      type: 'condition',
      field: node.field || '',
      operator: node.operator || '',
      value: node.value ?? '',
    },
  ];
}

function normalizeNode(node: FilterBuilderCondition, allowNestedGroups: boolean, maxDepth: number): FilterBuilderCondition {
  return {
    type: 'group',
    logic: node.logic || 'and',
    conditions: (node.conditions || []).flatMap((condition) => normalizeConditionNode(condition, 1, allowNestedGroups, maxDepth)),
  };
}

function normalizeValue(
  value: FilterBuilderGroupListValue | undefined,
  allowNestedGroups: boolean,
  maxDepth: number,
  singleGroup: boolean
): FilterBuilderGroupListValue {
  const groups = (value?.groups || [])
    .filter((group) => group.type === 'group')
    .map((group) => normalizeNode(group, allowNestedGroups, maxDepth));

  return {
    groups: singleGroup ? groups.slice(0, 1) : groups,
  };
}

type GroupEditorProps = {
  addGroupLabel?: string;
  addLabel: string;
  allowNestedGroups: boolean;
  compact?: boolean;
  depth: number;
  disabled?: boolean;
  emptyLabel?: string;
  fieldLabel: string;
  fields: FilterBuilderField[];
  group: FilterBuilderCondition;
  groupLabel?: string;
  hideGroupHeaderLabel?: boolean;
  logicLabel?: string;
  logicOptions?: Array<{ label: string; value: string }>;
  maxConditionsPerGroup: number;
  maxDepth: number;
  onChange: (group: FilterBuilderCondition) => void;
  onRemove?: () => void;
  operatorLabel: string;
  valueLabel: string;
  invalidRegexLabel?: string;
};

function GroupEditor({
  addGroupLabel,
  addLabel,
  allowNestedGroups,
  compact,
  depth,
  disabled,
  emptyLabel,
  fieldLabel,
  fields,
  group,
  groupLabel,
  hideGroupHeaderLabel,
  logicLabel,
  logicOptions,
  maxConditionsPerGroup,
  maxDepth,
  onChange,
  onRemove,
  operatorLabel,
  valueLabel,
  invalidRegexLabel,
}: GroupEditorProps) {
  const conditions = group.conditions || [];
  const selectedLogicLabel =
    logicOptions?.find((option) => option.value === (group.logic || logicOptions[0]?.value))?.label || group.logic || '';
  const controlHeightClass = compact ? 'h-9' : 'h-10';

  const updateConditions = (nextConditions: FilterBuilderCondition[]) => {
    onChange({
      type: 'group',
      logic: group.logic || 'and',
      conditions: nextConditions,
    });
  };

  const addCondition = () => {
    const nextCondition = buildLeafCondition(fields);
    if (!nextCondition) {
      return;
    }
    updateConditions([...conditions, nextCondition]);
  };

  const addGroup = () => {
    updateConditions([...conditions, buildGroupCondition()]);
  };

  return (
    <div className={cn('rounded-lg border bg-muted/30', compact ? 'p-2.5' : 'p-3')}>
      <div className='mb-2 flex flex-wrap items-center justify-between gap-2'>
        <div className='flex items-center gap-2'>
          {!hideGroupHeaderLabel && groupLabel ? (
            <span className='text-xs font-medium text-muted-foreground'>{groupLabel}</span>
          ) : null}
          {compact && logicOptions && logicOptions.length > 0 ? (
            <div className='flex items-center gap-1.5'>
              {logicLabel ? <span className='text-xs text-muted-foreground'>{logicLabel}</span> : null}
              <Select value={group.logic || logicOptions[0]?.value} onValueChange={(value) => onChange({ ...group, logic: value })} disabled={disabled}>
                <SelectTrigger className='h-7 w-[8.5rem] text-xs'>
                  <SelectValue placeholder={logicLabel} />
                </SelectTrigger>
                <SelectContent>
                  {logicOptions.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          ) : null}
        </div>
        <div className='flex gap-1'>
          {allowNestedGroups && depth < maxDepth && addGroupLabel ? (
            <Button type='button' variant='ghost' size='sm' onClick={addGroup} disabled={disabled} className='h-7 px-2 text-xs'>
              <IconPlus className='mr-1 h-3 w-3' />
              {addGroupLabel}
            </Button>
          ) : null}
          <Button type='button' variant='ghost' size='sm' onClick={addCondition} disabled={disabled || conditions.length >= maxConditionsPerGroup} className='h-7 px-2 text-xs'>
            <IconPlus className='mr-1 h-3 w-3' />
            {addLabel}
          </Button>
          {onRemove ? (
            <Button type='button' variant='ghost' size='sm' onClick={onRemove} disabled={disabled} className='h-7 px-2 text-xs text-muted-foreground hover:text-destructive'>
              <IconTrash className='h-3 w-3' />
            </Button>
          ) : null}
        </div>
      </div>

      {!compact ? (
        <div className='mb-3 flex items-center gap-2'>
          {logicLabel ? <span className='text-xs font-medium text-muted-foreground'>{logicLabel}</span> : null}
          {logicOptions && logicOptions.length > 0 ? (
            <Select value={group.logic || logicOptions[0]?.value} onValueChange={(value) => onChange({ ...group, logic: value })} disabled={disabled}>
              <SelectTrigger className='h-8 w-[10rem] text-xs'>
                <SelectValue placeholder={logicLabel} />
              </SelectTrigger>
              <SelectContent>
                {logicOptions.map((option) => (
                  <SelectItem key={option.value} value={option.value}>
                    {option.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : null}
        </div>
      ) : null}

      <div className={compact ? 'space-y-2' : 'space-y-3'}>
        {conditions.length === 0 ? <div className='text-xs text-muted-foreground'>{emptyLabel ?? 'No conditions'}</div> : null}
        {conditions.map((condition, index) => {
          const itemKey = `${depth}-${index}-${condition.type}-${condition.field || 'group'}`;

          if (condition.type === 'group') {
            return (
              <div key={itemKey}>
                {index > 0 && selectedLogicLabel ? (
                  <div className='relative mb-3 mt-1'>
                    <div className='absolute inset-0 flex items-center' aria-hidden='true'>
                      <div className='w-full border-t border-dashed' />
                    </div>
                    <div className='relative flex justify-center'>
                      <span className='bg-muted/50 px-2 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground'>
                        {selectedLogicLabel}
                      </span>
                    </div>
                  </div>
                ) : null}
                <div className='pl-4'>
                  <GroupEditor
                    addGroupLabel={addGroupLabel}
                    addLabel={addLabel}
                    allowNestedGroups={allowNestedGroups}
                    compact={compact}
                    depth={depth + 1}
                    disabled={disabled}
                    emptyLabel={emptyLabel}
                    fieldLabel={fieldLabel}
                    fields={fields}
                    group={normalizeNode(condition, allowNestedGroups, maxDepth)}
                    groupLabel={`Group ${depth + 1}`}
                    hideGroupHeaderLabel={hideGroupHeaderLabel}
                    logicLabel={logicLabel}
                    logicOptions={logicOptions}
                    maxConditionsPerGroup={maxConditionsPerGroup}
                    maxDepth={maxDepth}
                    onChange={(nextGroup) => {
                      updateConditions(conditions.map((item, itemIndex) => (itemIndex === index ? nextGroup : item)));
                    }}
                    onRemove={() => updateConditions(conditions.filter((_, itemIndex) => itemIndex !== index))}
                    operatorLabel={operatorLabel}
                    valueLabel={valueLabel}
                    invalidRegexLabel={invalidRegexLabel}
                  />
                </div>
              </div>
            );
          }

          const field = resolveField(fields, condition.field);
          if (!field) {
            return null;
          }

          const subValue = extractSubValue(field, condition.field);
          const operators = field.operators && field.operators.length > 0 ? field.operators : defaultOperatorsByType[field.type];
          const subListId = `filter-subfield-${index}-${depth}`;
          const fieldSelect = (
            <Select
              value={field.value}
              onValueChange={(fieldValue) => {
                const nextField = getFieldDefinition(fields, fieldValue);
                const nextOperators =
                  nextField?.operators && nextField.operators.length > 0 ? nextField.operators : defaultOperatorsByType[nextField?.type || 'string'];
                const nextOperator = nextOperators[0]?.value || '';

                updateConditions(
                  conditions.map((item, itemIndex) =>
                    itemIndex === index
                      ? {
                          type: 'condition',
                          field: buildConditionField(nextField, ''),
                          operator: nextOperator,
                          value: nextField ? getDefaultFieldValue(nextField, nextOperator) : '',
                        }
                      : item
                  )
                );
              }}
              disabled={disabled}
            >
              <SelectTrigger aria-label={fieldLabel} className={cn(controlHeightClass, 'w-full min-w-0 text-xs')} title={field.description}>
                <SelectValue placeholder={fieldLabel} />
              </SelectTrigger>
              <SelectContent>
                {fields.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    <div className='flex flex-col'>
                      <span>{item.label}</span>
                      {item.description ? (
                        <span className='text-muted-foreground text-[11px] font-normal'>{item.description}</span>
                      ) : null}
                    </div>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          );
          const subFieldInput = field.subField ? (
            <>
              <Input
                list={field.subField.suggestions && field.subField.suggestions.length > 0 ? subListId : undefined}
                type='text'
                value={subValue}
                disabled={disabled}
                aria-label={field.subField.label}
                placeholder={field.subField.placeholder || field.subField.label}
                onChange={(e) =>
                  updateConditions(
                    conditions.map((item, itemIndex) =>
                      itemIndex === index ? { ...item, field: buildConditionField(field, e.target.value) } : item
                    )
                  )
                }
                className={cn(controlHeightClass, 'min-w-0 text-xs')}
              />
              {field.subField.suggestions && field.subField.suggestions.length > 0 ? (
                <datalist id={subListId}>
                  {field.subField.suggestions.map((suggestion) => (
                    <option key={suggestion.value} value={suggestion.value}>
                      {suggestion.label}
                    </option>
                  ))}
                </datalist>
              ) : null}
            </>
          ) : null;
          // A field with exactly one operator (e.g. messages_text with regex)
          // renders no operator selector; the operator is implied.
          const hasSingleOperator = operators.length === 1 && condition.operator === operators[0].value;
          const operatorSelect = hasSingleOperator ? null : (
            <Select
              value={condition.operator}
              onValueChange={(operator) =>
                updateConditions(
                  conditions.map((item, itemIndex) => {
                    if (itemIndex !== index) {
                      return item;
                    }
                    const nextValue = field.transformValueOnOperatorChange
                      ? field.transformValueOnOperatorChange(item.value, item.operator, operator)
                      : item.value;
                    return { ...item, operator, value: nextValue };
                  })
                )
              }
              disabled={disabled}
            >
              <SelectTrigger aria-label={operatorLabel} className={cn(controlHeightClass, 'w-full min-w-0 text-xs')}>
                <SelectValue placeholder={operatorLabel} />
              </SelectTrigger>
              <SelectContent>
                {operators.map((operator) => (
                  <SelectItem key={operator.value} value={operator.value}>
                    {operator.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          );
          const isRegexOperator = condition.operator === 'regex' || condition.operator === 'not_regex';
          let regexError: string | null = null;
          if (isRegexOperator && typeof condition.value === 'string' && condition.value.length > 0) {
            const error = goRegexValidationError(condition.value);
            regexError = error ? invalidRegexLabel || error : null;
          }
          const valueControl = field.renderValue ? (
            field.renderValue({
              condition,
              field,
              operator: condition.operator || '',
              value: condition.value,
              onChange: (nextValue) =>
                updateConditions(conditions.map((item, itemIndex) => (itemIndex === index ? { ...item, value: nextValue } : item))),
              disabled,
              placeholder: field.placeholder,
              ariaLabel: valueLabel,
              invalid: Boolean(regexError),
            })
          ) : field.type === 'boolean' ? (
            <Select
              value={String(condition.value ?? true)}
              onValueChange={(nextValue) =>
                updateConditions(conditions.map((item, itemIndex) => (itemIndex === index ? { ...item, value: nextValue === 'true' } : item)))
              }
              disabled={disabled}
            >
              <SelectTrigger aria-label={valueLabel} className={cn(controlHeightClass, 'w-full min-w-0 text-xs')}>
                <SelectValue placeholder={valueLabel} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='true'>{field.booleanLabels?.trueLabel ?? 'true'}</SelectItem>
                <SelectItem value='false'>{field.booleanLabels?.falseLabel ?? 'false'}</SelectItem>
              </SelectContent>
            </Select>
          ) : field.options && field.options.length > 0 ? (
            <Select
              value={String(condition.value ?? '')}
              onValueChange={(nextValue) =>
                updateConditions(conditions.map((item, itemIndex) => (itemIndex === index ? { ...item, value: nextValue } : item)))
              }
              disabled={disabled}
            >
              <SelectTrigger aria-label={valueLabel} className={cn(controlHeightClass, 'w-full min-w-0 text-xs')}>
                <SelectValue placeholder={field.placeholder || valueLabel} />
              </SelectTrigger>
              <SelectContent>
                {field.options.map((option) => (
                  <SelectItem key={option.value} value={option.value}>
                    {option.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : (
            <Input
              type={field.type === 'number' ? 'number' : 'text'}
              min={field.type === 'number' ? 0 : undefined}
              value={String(condition.value ?? '')}
              disabled={disabled}
              aria-label={valueLabel}
              placeholder={field.placeholder}
              aria-invalid={Boolean(regexError)}
              onChange={(e) =>
                updateConditions(
                  conditions.map((item, itemIndex) =>
                    itemIndex === index
                      ? {
                          ...item,
                          value: field.type === 'number' ? (e.target.value === '' ? '' : Number(e.target.value)) : e.target.value,
                        }
                      : item
                  )
                )
              }
              className={cn(controlHeightClass, 'min-w-0 text-xs')}
            />
          );
          const wrappedValueControl = (
            <div className='flex flex-col min-w-0 w-full'>
              {valueControl}
              {regexError ? (
                <span className='text-[11px] text-destructive mt-1 leading-tight'>{regexError}</span>
              ) : null}
            </div>
          );
          const removeButton = (
            <Button
              type='button'
              variant='ghost'
              size='icon'
              disabled={disabled}
              onClick={() => updateConditions(conditions.filter((_, itemIndex) => itemIndex !== index))}
              className={cn(
                compact ? 'h-9 w-9' : 'h-10 w-10',
                'justify-self-end text-muted-foreground hover:text-destructive sm:justify-self-auto'
              )}
            >
              <IconTrash className='h-4 w-4' />
            </Button>
          );

          return (
            <div key={itemKey}>
              {index > 0 && selectedLogicLabel ? (
                <div className={compact ? 'relative mb-2 mt-0.5' : 'relative mb-3 mt-1'}>
                  <div className='absolute inset-0 flex items-center' aria-hidden='true'>
                    <div className='w-full border-t border-dashed' />
                  </div>
                  <div className='relative flex justify-center'>
                    <span className='bg-muted/50 px-2 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground'>
                      {selectedLogicLabel}
                    </span>
                  </div>
                </div>
              ) : null}
              {field.subField ? (
                <div className='space-y-2'>
                  <div className='grid grid-cols-1 gap-2 sm:grid-cols-2'>{fieldSelect}{subFieldInput}</div>
                  <div
                    className={
                      hasSingleOperator
                        ? 'grid grid-cols-[minmax(0,1fr)_2.5rem] gap-2 sm:items-start'
                        : 'grid grid-cols-[minmax(0,0.9fr)_minmax(0,1.25fr)_2.5rem] gap-2 sm:grid-cols-[minmax(0,0.8fr)_minmax(0,1.2fr)_2.5rem] sm:items-start'
                    }
                  >
                    {operatorSelect}
                    {wrappedValueControl}
                    {removeButton}
                  </div>
                </div>
              ) : (
                <div
                  className={
                    hasSingleOperator
                      ? 'grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1.2fr)_minmax(10rem,2.15fr)_2.5rem] sm:items-start'
                      : 'grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1.25fr)_minmax(0,0.85fr)_minmax(10rem,1.4fr)_2.25rem] sm:items-start'
                  }
                >
                  {fieldSelect}
                  {operatorSelect}
                  {wrappedValueControl}
                  {removeButton}
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}

export function FilterBuilder({
  addLabel,
  addGroupLabel,
  className,
  compact = false,
  disabled,
  emptyLabel,
  fieldLabel,
  fields,
  hideGroupHeaderLabel = false,
  logicLabel,
  logicOptions,
  maxConditionsPerGroup = 10,
  maxDepth = 1,
  onChange,
  operatorLabel,
  value,
  valueLabel,
  allowNestedGroups = false,
  groupJoinLabel,
  singleGroup = false,
  invalidRegexLabel,
}: FilterBuilderProps) {
  const normalizedValue = normalizeValue(value, allowNestedGroups, maxDepth, singleGroup);
  const displayGroups =
    singleGroup && normalizedValue.groups.length === 0 ? [buildGroupCondition()] : normalizedValue.groups;

  const updateGroups = (nextGroups: FilterBuilderCondition[]) => {
    onChange({
      groups: singleGroup ? nextGroups.slice(0, 1) : nextGroups,
    });
  };

  const addTopLevelGroup = () => {
    updateGroups([...normalizedValue.groups, buildGroupCondition()]);
  };

  return (
    <div className={cn('space-y-3', className)}>
      {!singleGroup ? (
        <div className='flex items-center justify-end'>
          <Button type='button' variant='outline' size='sm' onClick={addTopLevelGroup} disabled={disabled} className='h-8'>
            <IconPlus className='mr-1 h-3.5 w-3.5' />
            {addGroupLabel}
          </Button>
        </div>
      ) : null}

      {displayGroups.length === 0 ? (
        <div className='text-muted-foreground rounded-lg border border-dashed bg-muted/20 p-6 text-center text-sm'>
          {emptyLabel ?? 'No conditions'}
        </div>
      ) : (
        <div className='space-y-3'>
          {displayGroups.map((group, groupIndex) => (
            <div key={`top-group-${groupIndex}`} className='space-y-3'>
              {groupIndex > 0 && groupJoinLabel ? (
                <div className='relative py-2'>
                  <div className='absolute inset-0 flex items-center' aria-hidden='true'>
                    <div className='w-full border-t border-muted-foreground/20' />
                  </div>
                  <div className='relative flex justify-center'>
                    <span className='bg-background px-3 text-xs font-bold uppercase tracking-widest text-primary'>
                      {groupJoinLabel}
                    </span>
                  </div>
                </div>
              ) : null}
              <GroupEditor
                addGroupLabel={addGroupLabel}
                addLabel={addLabel}
                allowNestedGroups={allowNestedGroups}
                compact={compact}
                depth={1}
                disabled={disabled}
                emptyLabel={emptyLabel}
                fieldLabel={fieldLabel}
                fields={fields}
                group={group}
                groupLabel={`Group ${groupIndex + 1}`}
                hideGroupHeaderLabel={hideGroupHeaderLabel}
                logicLabel={logicLabel}
                logicOptions={logicOptions}
                maxConditionsPerGroup={maxConditionsPerGroup}
                maxDepth={maxDepth}
                onChange={(nextGroup) => updateGroups(displayGroups.map((item, itemIndex) => (itemIndex === groupIndex ? nextGroup : item)))}
                onRemove={singleGroup ? undefined : () => updateGroups(displayGroups.filter((_, itemIndex) => itemIndex !== groupIndex))}
                operatorLabel={operatorLabel}
                valueLabel={valueLabel}
                invalidRegexLabel={invalidRegexLabel}
              />
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
