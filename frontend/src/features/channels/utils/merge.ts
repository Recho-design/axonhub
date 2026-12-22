// Utility functions for merging channel override configurations
// Mirrors backend merge logic in internal/server/biz/channel_override.go and channel_override_template.go
import type { ChannelSettings, OverrideFilterCondition, OverrideOperation } from '../data/schema';

const REQUEST_HEADER_PREFIX = 'request_header.';

function canonicalHeaderKey(name: string): string {
  return name
    .trim()
    .split('-')
    .map((part) => (part ? part[0].toUpperCase() + part.slice(1).toLowerCase() : ''))
    .join('-');
}

function normalizeOverrideConditionValue(value: unknown): unknown {
  if (Array.isArray(value)) {
    return value.map(normalizeOverrideConditionValue);
  }
  if (value && typeof value === 'object') {
    const entries = Object.entries(value as Record<string, unknown>).sort(([a], [b]) => a.localeCompare(b));
    const normalized: Record<string, unknown> = {};
    for (const [k, v] of entries) {
      normalized[k] = normalizeOverrideConditionValue(v);
    }
    return normalized;
  }
  return value;
}

function normalizeOverrideCondition(condition: OverrideFilterCondition): Record<string, unknown> {
  const type = condition.type || 'condition';
  let logic = (condition.logic || '').trim().toLowerCase();
  let field = (condition.field || '').trim();
  const operator = (condition.operator || '').trim().toLowerCase();
  const value = normalizeOverrideConditionValue(condition.value);

  if (field.startsWith(REQUEST_HEADER_PREFIX)) {
    const headerName = field.slice(REQUEST_HEADER_PREFIX.length);
    field = REQUEST_HEADER_PREFIX + canonicalHeaderKey(headerName);
  }

  const normalized: Record<string, unknown> = { type };
  if (type === 'group') {
    logic = logic || 'and';
    normalized.logic = logic;
    normalized.conditions = (condition.conditions || []).map(normalizeOverrideCondition);
  } else {
    if (logic) normalized.logic = logic;
    if (field) normalized.field = field;
    if (operator) normalized.operator = operator;
    if (value !== undefined) normalized.value = value;
  }
  return normalized;
}

function normalizedOverrideConditionKey(op: OverrideOperation): string {
  const when = op.when ? normalizeOverrideCondition(op.when) : null;
  const condition = op.condition || '';
  return JSON.stringify({ when, condition });
}

function overrideConditionsEqual(left: OverrideOperation, right: OverrideOperation): boolean {
  return normalizedOverrideConditionKey(left) === normalizedOverrideConditionKey(right);
}

/**
 * Normalizes empty or whitespace-only parameter strings to "[]".
 * This ensures consistent representation across the system.
 */
export function normalizeOverrideParameters(params: string): string {
  if (!params || params.trim() === '') {
    return '[]';
  }
  return params;
}

/**
 * Merges override header operations with template header operations.
 * - For `set`, `set_if_absent`, and `delete` ops: match by `path` (case-insensitive) AND normalized condition
 * - Other ops (rename, copy): always appended from template
 * - Existing ops not matched by template are preserved
 */
export function mergeOverrideHeaders(existing: OverrideOperation[], template: OverrideOperation[]): OverrideOperation[] {
  const result: OverrideOperation[] = [...existing];

  for (const op of template) {
    if (op.op === 'rename' || op.op === 'copy') {
      result.push(op);
      continue;
    }

    const index = result.findIndex(
      (item) =>
        isReplacingOverrideOperation(item) &&
        (item.path || '').toLowerCase() === (op.path || '').toLowerCase() &&
        overrideConditionsEqual(item, op)
    );

    if (index === -1) {
      result.push(op);
      continue;
    }

    result[index] = op;
  }

  return result;
}

/**
 * Merges override body operations with template body operations.
 * - For `set`, `set_if_absent`, and `delete` ops: replace existing ops only when path AND normalized condition both match;
 *   operations with different conditions on the same path coexist.
 * - Template ops are preserved in order because multiple conditions at the same path are meaningful
 * - For `rename`, `copy`, and array ops: always appended from template
 * - Existing ops not matched by template are preserved
 */
export function mergeOverrideOperations(existing: OverrideOperation[], template: OverrideOperation[]): OverrideOperation[] {
  const result: OverrideOperation[] = [];
  const usedTemplate = new Array<boolean>(template.length).fill(false);
  const emittedConditions = new Set<string>();

  for (const existingOp of existing) {
    if (isReplacingOverrideOperation(existingOp)) {
      const conditionKey = normalizedOverrideConditionKey(existingOp);
      const groupKey = `${existingOp.path || ''}\x00${conditionKey}`;
      if (emittedConditions.has(groupKey)) {
        continue;
      }
      let matched = false;
      for (let i = 0; i < template.length; i++) {
        const replacement = template[i];
        if (
          isReplacingOverrideOperation(replacement) &&
          (replacement.path || '') === (existingOp.path || '') &&
          overrideConditionsEqual(existingOp, replacement)
        ) {
          result.push(replacement);
          usedTemplate[i] = true;
          matched = true;
        }
      }
      if (matched) {
        emittedConditions.add(groupKey);
        continue;
      }
    }
    result.push(existingOp);
  }

  for (let i = 0; i < template.length; i++) {
    if (!usedTemplate[i]) {
      result.push(template[i]);
    }
  }

  return result;
}

function isReplacingOverrideOperation(op: OverrideOperation): boolean {
  return op.op === 'set' || op.op === 'set_if_absent' || op.op === 'delete';
}

export function mergeChannelSettingsForUpdate(
  existing: ChannelSettings | null | undefined,
  patch: Partial<ChannelSettings>
): ChannelSettings {
  const hasOwn = (key: keyof ChannelSettings) => Object.prototype.hasOwnProperty.call(patch, key);
  const pick = <K extends keyof ChannelSettings>(key: K, fallback: ChannelSettings[K]): ChannelSettings[K] => {
    if (!hasOwn(key)) {
      return fallback;
    }
    const value = patch[key];
    return value === undefined ? fallback : (value as ChannelSettings[K]);
  };

  return {
    realtime: pick('realtime', existing?.realtime ?? null),
    extraModelPrefix: pick('extraModelPrefix', existing?.extraModelPrefix ?? ''),
    modelMappings: pick('modelMappings', existing?.modelMappings ?? []),
    autoTrimedModelPrefixes: pick('autoTrimedModelPrefixes', existing?.autoTrimedModelPrefixes ?? []),
    hideOriginalModels: pick('hideOriginalModels', existing?.hideOriginalModels ?? false),
    hideMappedModels: pick('hideMappedModels', existing?.hideMappedModels ?? false),
    lowercaseModelId: pick('lowercaseModelId', existing?.lowercaseModelId ?? false),
    syncModelPrices: pick('syncModelPrices', existing?.syncModelPrices ?? false),
    bodyOverrideOperations: pick('bodyOverrideOperations', existing?.bodyOverrideOperations ?? []),
    headerOverrideOperations: pick('headerOverrideOperations', existing?.headerOverrideOperations ?? []),
    proxy: pick('proxy', existing?.proxy ?? null),
    transformOptions: pick('transformOptions', existing?.transformOptions ?? undefined),
    passThroughUserAgent: pick('passThroughUserAgent', existing?.passThroughUserAgent ?? null),
    passThroughBody: pick('passThroughBody', existing?.passThroughBody ?? null),
    preferResponsesWebSocket: pick('preferResponsesWebSocket', existing?.preferResponsesWebSocket ?? undefined),
    rateLimit: pick('rateLimit', existing?.rateLimit ?? null),
    retryableStatusCodes: pick('retryableStatusCodes', existing?.retryableStatusCodes ?? []),
    retryableErrorPatterns: pick('retryableErrorPatterns', existing?.retryableErrorPatterns ?? []),
    maxSingleChannelRetries: pick('maxSingleChannelRetries', existing?.maxSingleChannelRetries ?? null),

    responseTimeout: pick('responseTimeout', existing?.responseTimeout ?? null),
    modelProtocols: pick('modelProtocols', existing?.modelProtocols ?? []),
    apiKeyStrategy: pick('apiKeyStrategy', existing?.apiKeyStrategy ?? null),
    apiKeyRoundRobinSwitchAfter: pick('apiKeyRoundRobinSwitchAfter', existing?.apiKeyRoundRobinSwitchAfter ?? null),
    providerQuota: pick('providerQuota', existing?.providerQuota ?? null),
    quotaRoutingMode: pick('quotaRoutingMode', existing?.quotaRoutingMode ?? undefined),
  };
}

/**
 * Deep merges two JSON object strings.
 * - Both inputs must be JSON objects
 * - Nested objects are merged recursively
 * - Scalars and arrays are overwritten by template
 */
export function mergeOverrideParameters(existing: string, template: string): string {
  try {
    const existingObj = parseJSONObject(existing);
    const templateObj = parseJSONObject(template);

    const merged = deepMergeObjects(existingObj, templateObj);

    // Use compact format to match backend
    return JSON.stringify(merged);
  } catch {
    // If parsing fails, return template
    return template;
  }
}

function parseJSONObject(input: string): Record<string, any> {
  const trimmed = input.trim();
  if (!trimmed) {
    return {};
  }

  const parsed = JSON.parse(trimmed);

  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    throw new Error('Input must be a JSON object');
  }

  return parsed;
}

function deepMergeObjects(base: Record<string, any>, override: Record<string, any>): Record<string, any> {
  const result: Record<string, any> = { ...base };

  for (const [key, overrideVal] of Object.entries(override)) {
    const baseVal = result[key];

    // If both values are objects (and not arrays), merge recursively
    if (
      baseVal &&
      typeof baseVal === 'object' &&
      !Array.isArray(baseVal) &&
      overrideVal &&
      typeof overrideVal === 'object' &&
      !Array.isArray(overrideVal)
    ) {
      result[key] = deepMergeObjects(baseVal, overrideVal);
    } else {
      // Otherwise, override with template value
      result[key] = overrideVal;
    }
  }

  return result;
}
