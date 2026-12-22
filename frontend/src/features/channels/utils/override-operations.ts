// Shared helpers for editing channel override header/body operations.
// Used by the per-channel override dialog and the standalone template manager.
import { z } from 'zod';
import type { TFunction } from 'i18next';
import { goRegexValidationError } from '@/lib/go-regexp';
import { OverrideFilterCondition, OverrideOperation, overrideOperationSchema } from '../data/schema';

export type OpType = OverrideOperation['op'];

export function parseValueForDisplay(value: any): string {
  if (value === undefined || value === null) return '';
  if (typeof value === 'string') return value;
  return JSON.stringify(value);
}

export const AUTH_HEADER_KEYS = ['authorization', 'proxy-authorization', 'x-api-key', 'x-api-secret', 'x-api-token'];

// Mirrors backend httpclient.IsSensitiveHeader (lowercase canonical names).
export const SENSITIVE_REQUEST_HEADER_KEYS = [
  'authorization',
  'api-key',
  'x-api-key',
  'x-api-secret',
  'x-api-token',
  'x-goog-api-key',
  'x-google-api-key',
  'cookie',
  'set-cookie',
  'proxy-authorization',
  'www-authenticate',
] as const;

const SENSITIVE_REQUEST_HEADER_KEY_SET = new Set<string>(SENSITIVE_REQUEST_HEADER_KEYS);

export function isSensitiveRequestHeader(headerName?: string | null): boolean {
  const normalized = (headerName || '').trim().toLowerCase();
  return normalized !== '' && SENSITIVE_REQUEST_HEADER_KEY_SET.has(normalized);
}

export const REQUEST_HEADER_FIELD_PREFIX = 'request_header.';

export const overrideFormSchema = z.object({
  headerOverrideOperations: z.array(overrideOperationSchema).optional(),
  bodyOverrideOperations: z.array(overrideOperationSchema).optional(),
});

export type OverrideFormValues = z.infer<typeof overrideFormSchema>;

export const OP_LABELS: Record<OpType, string> = {
  set: 'channels.dialogs.settings.overrides.body.opSet',
  set_if_absent: 'channels.dialogs.settings.overrides.body.opSetIfAbsent',
  delete: 'channels.dialogs.settings.overrides.body.opDelete',
  rename: 'channels.dialogs.settings.overrides.body.opRename',
  copy: 'channels.dialogs.settings.overrides.body.opCopy',
  array_append: 'channels.dialogs.settings.overrides.body.opArrayAppend',
  array_prepend: 'channels.dialogs.settings.overrides.body.opArrayPrepend',
  array_insert: 'channels.dialogs.settings.overrides.body.opArrayInsert',
  array_remove: 'channels.dialogs.settings.overrides.body.opArrayRemove',
};

export const COMMON_BODY_OP_TYPES: OpType[] = ['set', 'set_if_absent', 'delete', 'rename', 'copy'];
export const ARRAY_BODY_OP_TYPES: OpType[] = ['array_append', 'array_prepend', 'array_insert', 'array_remove'];

// Body operations support array manipulation; headers only support scalar set/delete/rename/copy.
export const BODY_OP_TYPES: OpType[] = [...COMMON_BODY_OP_TYPES, ...ARRAY_BODY_OP_TYPES];
export const HEADER_OP_TYPES: OpType[] = ['set', 'delete', 'rename', 'copy'];

const ARRAY_OPS: OpType[] = ARRAY_BODY_OP_TYPES;
const ARRAY_INSERT_OPS: OpType[] = ['array_append', 'array_prepend', 'array_insert'];

export function isArrayOp(op: OpType | undefined): boolean {
  return !!op && ARRAY_OPS.includes(op);
}

export function isArrayInsertOp(op: OpType | undefined): boolean {
  return !!op && ARRAY_INSERT_OPS.includes(op);
}

export function isValidBodyOp(op: OverrideOperation): boolean {
  if (op.op === 'set_if_absent') return !!op.path?.trim() && parseValueForDisplay(op.value).trim() !== '';
  if (op.op === 'set' || op.op === 'delete') return !!op.path?.trim();
  if (op.op === 'rename' || op.op === 'copy') return !!op.from?.trim() && !!op.to?.trim();
  if (op.op === 'array_append' || op.op === 'array_prepend') return !!op.path?.trim();
  if (op.op === 'array_insert') return !!op.path?.trim() && typeof op.index === 'number';
  if (op.op === 'array_remove') return !!op.path?.trim() && !!op.match?.path?.trim() && !!op.match?.eq?.trim();
  return false;
}

export function isValidHeaderOp(op: OverrideOperation): boolean {
  if (op.op === 'set' || op.op === 'delete') return !!op.path?.trim();
  if (op.op === 'rename' || op.op === 'copy') return !!op.from?.trim() && !!op.to?.trim();
  return false;
}

export function collectWhenAPIKeyIDs(when?: OverrideFilterCondition | null): number[] {
  if (!when) return [];
  const ids = new Set<number>();

  const walk = (node: OverrideFilterCondition) => {
    if (node.type === 'group') {
      (node.conditions || []).forEach(walk);
      return;
    }
    if (node.field !== 'api_key_id') return;
    if (typeof node.value === 'number' && Number.isInteger(node.value) && node.value > 0) {
      ids.add(node.value);
    } else if (Array.isArray(node.value)) {
      node.value.forEach((item) => {
        if (typeof item === 'number' && Number.isInteger(item) && item > 0) {
          ids.add(item);
        }
      });
    }
  };

  walk(when);
  return Array.from(ids);
}

export function collectOperationsAPIKeyIDs(ops: OverrideOperation[] = []): number[] {
  const ids = new Set<number>();
  ops.forEach((op) => {
    collectWhenAPIKeyIDs(op.when).forEach((id) => ids.add(id));
  });
  return Array.from(ids);
}

export function hasNonEmptyWhen(when?: OverrideFilterCondition | null): boolean {
  if (!when) return false;
  if (when.type === 'group') {
    return (when.conditions || []).some((child) => hasNonEmptyWhen(child));
  }
  return Boolean(when.field || when.operator);
}

function sanitizeWhenConditionNode(node: OverrideFilterCondition): OverrideFilterCondition | null {
  if (node.type === 'group') {
    const children = (node.conditions || [])
      .map(sanitizeWhenConditionNode)
      .filter((item): item is OverrideFilterCondition => item !== null);
    if (children.length === 0) {
      return null;
    }
    return {
      type: 'group',
      logic: node.logic === 'or' ? 'or' : 'and',
      conditions: children,
    };
  }

  const field = (node.field || '').trim();
  const operator = (node.operator || '').trim();
  let value = node.value;

  if (field === 'api_key_id') {
    if (operator === 'in' || operator === 'not_in') {
      if (Array.isArray(value)) {
        value = Array.from(
          new Set(value.map((v) => Number(v)).filter((v) => Number.isInteger(v) && v > 0))
        );
      }
    } else if (value !== '' && value !== undefined && value !== null) {
      const parsed = Number(value);
      if (Number.isInteger(parsed) && parsed > 0) {
        value = parsed;
      }
    }
  } else if (field === 'stream') {
    if (typeof value === 'string') {
      value = value === 'true';
    }
  } else if (typeof value === 'string') {
    value = value.trim();
  }

  return {
    type: 'condition',
    field,
    operator,
    value,
  };
}

/**
 * Cleans an override operation before submission:
 * - Drops empty `when` condition groups (`undefined`).
 * - Ensures `when` and `condition` are mutually exclusive (when takes precedence if non-empty).
 */
export function sanitizeOverrideOperationForSubmit(op: OverrideOperation): OverrideOperation {
  const cleanedWhen = op.when ? sanitizeWhenConditionNode(op.when) : null;
  const trimmedCondition = op.condition?.trim() || '';

  const next: OverrideOperation = { ...op };
  if (cleanedWhen) {
    next.when = cleanedWhen;
    delete next.condition;
  } else {
    delete next.when;
    if (trimmedCondition) {
      next.condition = trimmedCondition;
    } else {
      delete next.condition;
    }
  }
  return next;
}

export function sanitizeOverrideOperationsForSubmit(ops: OverrideOperation[]): OverrideOperation[] {
  return ops.map(sanitizeOverrideOperationForSubmit);
}

const STRING_MODEL_OPERATORS = new Set(['eq', 'ne', 'contains', 'not_contains', 'start_with', 'end_with', 'regex', 'not_regex']);
const HEADER_OPERATORS = new Set(['eq', 'ne', 'contains', 'not_contains', 'start_with', 'end_with']);
const EQUALITY_OPERATORS = new Set(['eq', 'ne']);
const API_KEY_OPERATORS = new Set(['eq', 'ne', 'in', 'not_in']);

function validateWhenNode(
  t: TFunction,
  node: OverrideFilterCondition,
  index: number,
  isHeader: boolean,
  depth = 1
): string | null {
  const opIndex = index + 1;
  const keyPrefix = isHeader
    ? 'channels.dialogs.settings.overrides.validation.headerCondition'
    : 'channels.dialogs.settings.overrides.validation.bodyCondition';

  if (node.type === 'group') {
    if (depth > 2) {
      return t(`${keyPrefix}MaxDepth`, { index: opIndex });
    }
    const children = node.conditions || [];
    if (children.length === 0) {
      return null;
    }
    for (const child of children) {
      const nextDepth = child.type === 'group' ? depth + 1 : depth;
      const err = validateWhenNode(t, child, index, isHeader, nextDepth);
      if (err) return err;
    }
    return null;
  }

  const field = (node.field || '').trim();
  const operator = (node.operator || '').trim();

  if (!field) {
    return t(`${keyPrefix}FieldRequired`, { index: opIndex });
  }
  if (!operator) {
    return t(`${keyPrefix}OperatorRequired`, { index: opIndex });
  }

  if (field.startsWith(REQUEST_HEADER_FIELD_PREFIX)) {
    const headerName = field.slice(REQUEST_HEADER_FIELD_PREFIX.length).trim();
    if (!headerName) {
      return t(`${keyPrefix}HeaderNameRequired`, { index: opIndex });
    }
    if (isSensitiveRequestHeader(headerName)) {
      return t(`${keyPrefix}SensitiveHeader`, { index: opIndex, header: headerName });
    }
    if (!HEADER_OPERATORS.has(operator)) {
      return t(`${keyPrefix}InvalidOperator`, { index: opIndex });
    }
    if (typeof node.value !== 'string' || !node.value.trim()) {
      return t(`${keyPrefix}ValueRequired`, { index: opIndex });
    }
    return null;
  }

  switch (field) {
    case 'api_key_id': {
      if (!API_KEY_OPERATORS.has(operator)) {
        return t(`${keyPrefix}InvalidOperator`, { index: opIndex });
      }
      if (operator === 'in' || operator === 'not_in') {
        if (
          !Array.isArray(node.value) ||
          node.value.length === 0 ||
          node.value.some((v) => typeof v !== 'number' || !Number.isInteger(v) || v <= 0)
        ) {
          return t(`${keyPrefix}APIKeyRequired`, { index: opIndex });
        }
      } else if (typeof node.value !== 'number' || !Number.isInteger(node.value) || node.value <= 0) {
        return t(`${keyPrefix}APIKeyRequired`, { index: opIndex });
      }
      return null;
    }
    case 'request_model':
    case 'model': {
      if (!STRING_MODEL_OPERATORS.has(operator)) {
        return t(`${keyPrefix}InvalidOperator`, { index: opIndex });
      }
      if (typeof node.value !== 'string' || !node.value.trim()) {
        return t(`${keyPrefix}ValueRequired`, { index: opIndex });
      }
      if ((operator === 'regex' || operator === 'not_regex') && goRegexValidationError(node.value)) {
        return t(`${keyPrefix}InvalidRegex`, { index: opIndex });
      }
      return null;
    }
    case 'reasoning_effort':
    case 'request_format': {
      if (!EQUALITY_OPERATORS.has(operator)) {
        return t(`${keyPrefix}InvalidOperator`, { index: opIndex });
      }
      if (typeof node.value !== 'string' || !node.value.trim()) {
        return t(`${keyPrefix}ValueRequired`, { index: opIndex });
      }
      return null;
    }
    case 'stream': {
      if (!EQUALITY_OPERATORS.has(operator)) {
        return t(`${keyPrefix}InvalidOperator`, { index: opIndex });
      }
      if (typeof node.value !== 'boolean') {
        return t(`${keyPrefix}ValueRequired`, { index: opIndex });
      }
      return null;
    }
    default:
      return t(`${keyPrefix}InvalidField`, { index: opIndex });
  }
}

function validateOperationCondition(t: TFunction, op: OverrideOperation, index: number, isHeader: boolean): string | null {
  const hasWhen = hasNonEmptyWhen(op.when);
  const hasTemplate = Boolean(op.condition?.trim());

  if (hasWhen && hasTemplate) {
    const keyPrefix = isHeader
      ? 'channels.dialogs.settings.overrides.validation.headerCondition'
      : 'channels.dialogs.settings.overrides.validation.bodyCondition';
    return t(`${keyPrefix}Conflict`, { index: index + 1 });
  }

  if (hasWhen && op.when) {
    return validateWhenNode(t, op.when, index, isHeader, 1);
  }

  return null;
}

/**
 * Validates header and body operations, returning the first human-readable
 * error message to show, or null when everything is valid.
 */
export function validateOverrideOperations(
  t: TFunction,
  headerOps: OverrideOperation[],
  bodyOps: OverrideOperation[]
): string | null {
  for (let i = 0; i < bodyOps.length; i++) {
    const op = bodyOps[i];
    if (op.op === 'set' || op.op === 'set_if_absent' || op.op === 'delete' || isArrayOp(op.op)) {
      if (!op.path?.trim()) {
        return t('channels.dialogs.settings.overrides.validation.emptyPath', { index: i + 1, op: op.op });
      }
    }
    if (op.op === 'set_if_absent' && parseValueForDisplay(op.value).trim() === '') {
      return t('channels.dialogs.settings.overrides.validation.missingValue', { index: i + 1, op: op.op });
    }
    if (op.op === 'rename' || op.op === 'copy') {
      if (!op.from?.trim() || !op.to?.trim()) {
        return t('channels.dialogs.settings.overrides.validation.emptyFromTo', { index: i + 1, op: op.op });
      }
    }
    if (op.op === 'array_insert' && typeof op.index !== 'number') {
      return t('channels.dialogs.settings.overrides.validation.missingIndex', { index: i + 1 });
    }
    if (op.op === 'array_remove') {
      if (!op.match?.path?.trim() || !op.match?.eq?.trim()) {
        return t('channels.dialogs.settings.overrides.validation.missingMatch', { index: i + 1 });
      }
    }
    const conditionError = validateOperationCondition(t, op, i, false);
    if (conditionError) {
      return conditionError;
    }
  }

  for (let i = 0; i < headerOps.length; i++) {
    const op = headerOps[i];
    if (op.op === 'set' || op.op === 'delete') {
      if (!op.path?.trim()) {
        return t('channels.dialogs.settings.overrides.validation.emptyHeaderPath', { index: i + 1, op: op.op });
      }
    }
    if (op.op === 'rename' || op.op === 'copy') {
      if (!op.from?.trim() || !op.to?.trim()) {
        return t('channels.dialogs.settings.overrides.validation.emptyHeaderFromTo', { index: i + 1, op: op.op });
      }
    }
    const conditionError = validateOperationCondition(t, op, i, true);
    if (conditionError) {
      return conditionError;
    }
  }

  return null;
}
