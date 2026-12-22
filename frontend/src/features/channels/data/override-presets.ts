// 职责: 提供渠道覆写可视化条件的请求协议、常用参数、常用请求头及常用值预设常量。
// 关联文件:
//   frontend/src/features/channels/components/override-condition-editor.tsx
//   frontend/src/features/channels/components/override-operation-rows.tsx
//   frontend/src/locales/zh-CN/channels.json
//   frontend/src/locales/en/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-i18n.md

export const REQUEST_FORMAT_OPTIONS = [
  'openai/chat_completions',
  'openai/completions',
  'openai/responses',
  'openai/realtime',
  'openai/responses_compact',
  'openai/image_generation',
  'openai/image_edit',
  'openai/image_variation',
  'openai/embeddings',
  'openai/video',
  'openai/moderations',
  'openai/alpha_search',
  'openai/decisions',
  'openai/audio_speech',
  'openai/audio_transcriptions',
  'openai/audio_translations',
  'anthropic/messages',
  'gemini/contents',
  'gemini/interactions',
  'gemini/embeddings',
  'aisdk/text',
  'aisdk/datastream',
  'jina/rerank',
  'jina/embeddings',
  'typesafe/systemone',
  'ollama/chat',
  'seedance/video',
] as const;

export const REASONING_EFFORT_SUGGESTIONS = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'] as const;

export const REQUEST_HEADER_CONDITION_SUGGESTIONS = [
  'User-Agent',
  'X-Title',
  'HTTP-Referer',
  'anthropic-beta',
  'OpenAI-Beta',
  'Accept-Language',
  'X-Model',
  'X-Request-Id',
  'X-Trace-Id',
  'Origin',
  'Referer',
] as const;

export interface OverrideFieldPreset {
  value: string;
  descKey: string;
}

export const BODY_PATH_PRESETS: OverrideFieldPreset[] = [
  { value: 'temperature', descKey: 'channels.dialogs.settings.overrides.presets.body.temperature' },
  { value: 'top_p', descKey: 'channels.dialogs.settings.overrides.presets.body.top_p' },
  { value: 'max_tokens', descKey: 'channels.dialogs.settings.overrides.presets.body.max_tokens' },
  { value: 'max_completion_tokens', descKey: 'channels.dialogs.settings.overrides.presets.body.max_completion_tokens' },
  { value: 'reasoning_effort', descKey: 'channels.dialogs.settings.overrides.presets.body.reasoning_effort' },
  { value: 'thinking.type', descKey: 'channels.dialogs.settings.overrides.presets.body.thinking_type' },
  { value: 'thinking.budget_tokens', descKey: 'channels.dialogs.settings.overrides.presets.body.thinking_budget_tokens' },
  { value: 'service_tier', descKey: 'channels.dialogs.settings.overrides.presets.body.service_tier' },
  { value: 'parallel_tool_calls', descKey: 'channels.dialogs.settings.overrides.presets.body.parallel_tool_calls' },
  { value: 'tool_choice', descKey: 'channels.dialogs.settings.overrides.presets.body.tool_choice' },
  { value: 'store', descKey: 'channels.dialogs.settings.overrides.presets.body.store' },
  { value: 'presence_penalty', descKey: 'channels.dialogs.settings.overrides.presets.body.presence_penalty' },
  { value: 'frequency_penalty', descKey: 'channels.dialogs.settings.overrides.presets.body.frequency_penalty' },
];

export const HEADER_KEY_PRESETS: OverrideFieldPreset[] = [
  { value: 'User-Agent', descKey: 'channels.dialogs.settings.overrides.presets.headers.User-Agent' },
  { value: 'X-Title', descKey: 'channels.dialogs.settings.overrides.presets.headers.X-Title' },
  { value: 'HTTP-Referer', descKey: 'channels.dialogs.settings.overrides.presets.headers.HTTP-Referer' },
  { value: 'anthropic-beta', descKey: 'channels.dialogs.settings.overrides.presets.headers.anthropic-beta' },
  { value: 'OpenAI-Beta', descKey: 'channels.dialogs.settings.overrides.presets.headers.OpenAI-Beta' },
  { value: 'Accept-Language', descKey: 'channels.dialogs.settings.overrides.presets.headers.Accept-Language' },
];

export interface QuickValueOption {
  value: string;
  label?: string;
}

export const BODY_QUICK_VALUES_BY_PATH: Record<string, QuickValueOption[]> = {
  store: [{ value: 'true' }, { value: 'false' }],
  parallel_tool_calls: [{ value: 'true' }, { value: 'false' }],
  reasoning_effort: [
    { value: 'none' },
    { value: 'minimal' },
    { value: 'low' },
    { value: 'medium' },
    { value: 'high' },
    { value: 'xhigh' },
    { value: 'max' },
  ],
  'thinking.type': [{ value: 'enabled' }, { value: 'disabled' }, { value: 'adaptive' }],
  service_tier: [{ value: 'auto' }, { value: 'default' }, { value: 'flex' }, { value: 'priority' }],
  tool_choice: [{ value: 'auto' }, { value: 'none' }, { value: 'required' }],
};
