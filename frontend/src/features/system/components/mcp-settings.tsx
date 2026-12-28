// 职责: 管理内置 MCP Server 的开关、鉴权密钥轮换、按需复制与客户端接入配置。
// 关联文件:
//   frontend/src/features/system/data/system.ts
//   frontend/src/features/system/pages.ts
//   frontend/src/lib/app-path.ts
//   frontend/src/lib/clipboard.ts
//   frontend/src/hooks/usePermissions.ts
//   frontend/src/components/ai-elements/masked-code-block.tsx
//   frontend/src/locales/en/system.json
//   frontend/src/locales/zh-CN/system.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   仅 Owner 可读写；未设置密钥时后端拒绝单独开启，清除密钥时需同步传 enabled: false。
//   后端对新密钥可逆加密，前端仅在用户点击复制时通过 mcpToken 按需拉取明文且不写入 React Query 缓存，默认脱敏展示；
//   升级前仅存哈希的旧密钥（canCopyToken=false）不可按需复制，需重新生成或重设一次。

'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertCircle,
  AlertTriangle,
  Check,
  Copy,
  Eye,
  EyeOff,
  HelpCircle,
  KeyRound,
  Loader2,
  RefreshCw,
  Trash2,
} from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { appPath } from '@/lib/app-path';
import { copyTextToClipboard } from '@/lib/clipboard';
import { useAuthStore } from '@/stores/authStore';
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard';
import { usePermissions } from '@/hooks/usePermissions';
import { Alert, AlertDescription } from '@/components/ui/alert';
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from '@/components/ui/alert-dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Separator } from '@/components/ui/separator';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { MaskedCodeBlock, MaskedCodeBlockCopyButton } from '@/components/ai-elements/masked-code-block';
import { useFetchMCPToken, useMCPSettings, useUpdateMCPSettings } from '../data/system';

const TOKEN_PLACEHOLDER = '<YOUR_MCP_TOKEN>';
const MIN_TOKEN_CHARS = 16;
const MAX_TOKEN_BYTES = 72;

type ClientTab = 'claudeCode' | 'opencode' | 'cursor' | 'generic';
type TokenIssue = 'tooShort' | 'tooLong' | 'invalidChars';

interface ClientSnippet {
  readonly language: 'bash' | 'json';
  readonly display: string;
  readonly real: string;
}

const CAPABILITY_KEYS = ['channels', 'apiKeys', 'models', 'requests'] as const;

function utf8ByteLength(value: string): number {
  return new TextEncoder().encode(value).length;
}

function validateCustomToken(raw: string): TokenIssue | null {
  const value = raw.trim();
  if ([...value].length < MIN_TOKEN_CHARS) return 'tooShort';
  if (utf8ByteLength(value) > MAX_TOKEN_BYTES) return 'tooLong';
  if (/[\s\u0000-\u001F\u007F]/.test(value)) return 'invalidChars';
  return null;
}

function buildMcpEndpoint(): string {
  const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:8090';
  return `${origin}${appPath('/mcp')}`;
}

function maskPlainToken(token: string): string {
  const chars = [...token];
  if (token.startsWith('axmcp_') && chars.length > 10) {
    return `axmcp_...${chars.slice(-4).join('')}`;
  }
  if (chars.length <= 4) return '••••';
  return `••••...${chars.slice(-4).join('')}`;
}

function formatUpdatedAt(iso: string | null | undefined, locale: string): string | null {
  if (!iso) return null;
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return null;
  return date.toLocaleString(locale || undefined, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

function buildClientSnippets(endpoint: string, plainToken: string | null): Record<ClientTab, ClientSnippet> {
  const realToken = plainToken || TOKEN_PLACEHOLDER;
  const displayToken = plainToken ? maskPlainToken(plainToken) : TOKEN_PLACEHOLDER;

  const makeClaudeCode = (token: string) =>
    `claude mcp add --transport http axonhub ${endpoint} \\\n  --header "Authorization: Bearer ${token}"`;

  const makeOpencode = (token: string) =>
    JSON.stringify(
      {
        $schema: 'https://opencode.ai/config.json',
        mcp: {
          servers: {
            axonhub: {
              type: 'remote',
              url: endpoint,
              oauth: false,
              headers: {
                Authorization: `Bearer ${token}`,
              },
            },
          },
        },
      },
      null,
      2
    );

  const makeCursor = (token: string) =>
    JSON.stringify(
      {
        mcpServers: {
          axonhub: {
            type: 'http',
            url: endpoint,
            headers: {
              Authorization: `Bearer ${token}`,
            },
          },
        },
      },
      null,
      2
    );

  const makeGeneric = (token: string) =>
    JSON.stringify(
      {
        mcpServers: {
          axonhub: {
            transport: 'streamable-http',
            url: endpoint,
            headers: {
              Authorization: `Bearer ${token}`,
            },
          },
        },
      },
      null,
      2
    );

  return {
    claudeCode: { language: 'bash', display: makeClaudeCode(displayToken), real: makeClaudeCode(realToken) },
    opencode: { language: 'json', display: makeOpencode(displayToken), real: makeOpencode(realToken) },
    cursor: { language: 'json', display: makeCursor(displayToken), real: makeCursor(realToken) },
    generic: { language: 'json', display: makeGeneric(displayToken), real: makeGeneric(realToken) },
  };
}

export function MCPSettings() {
  const userID = useAuthStore((state) => state.auth.user?.id ?? 'signed-out');
  return <MCPSettingsContent key={userID} />;
}

function MCPSettingsContent() {
  const { t, i18n } = useTranslation();
  const { isOwner } = usePermissions();
  const query = useMCPSettings();
  const update = useUpdateMCPSettings();
  const fetchToken = useFetchMCPToken();

  const [plainToken, setPlainToken] = useState<string | null>(null);
  const [tokenVisible, setTokenVisible] = useState(true);
  const [isCurrentTokenCopied, setIsCurrentTokenCopied] = useState(false);
  const [customDialogOpen, setCustomDialogOpen] = useState(false);
  const [regenerateDialogOpen, setRegenerateDialogOpen] = useState(false);
  const [clearDialogOpen, setClearDialogOpen] = useState(false);
  const [activeClientTab, setActiveClientTab] = useState<ClientTab>('claudeCode');

  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearCopyTimer = () => {
    if (copyTimerRef.current) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  };

  useEffect(() => clearCopyTimer, []);

  const endpoint = useMemo(() => buildMcpEndpoint(), []);
  const snippets = useMemo(() => buildClientSnippets(endpoint, plainToken), [endpoint, plainToken]);

  const { isCopied: isEndpointCopied, handleCopy: handleCopyEndpoint } = useCopyToClipboard({
    text: endpoint,
    copyMessage: t('system.mcp.endpoint.copied'),
  });

  const { isCopied: isPlainTokenCopied, handleCopy: handleCopyPlainToken } = useCopyToClipboard({
    text: plainToken ?? '',
    copyMessage: t('system.mcp.token.copied'),
  });

  const resetCurrentTokenCopyState = () => {
    clearCopyTimer();
    setIsCurrentTokenCopied(false);
  };

  const markCurrentTokenCopied = () => {
    setIsCurrentTokenCopied(true);
    clearCopyTimer();
    copyTimerRef.current = setTimeout(() => {
      setIsCurrentTokenCopied(false);
      copyTimerRef.current = null;
    }, 2000);
  };

  if (!isOwner) {
    return (
      <Alert data-testid='mcp-owner-only'>
        <AlertCircle />
        <AlertDescription>{t('common.routeGuard.noPermission')}</AlertDescription>
      </Alert>
    );
  }

  if (query.isPending) {
    return (
      <div className='flex h-32 items-center justify-center'>
        <Loader2 className='h-5 w-5 animate-spin' />
        <span className='text-muted-foreground ml-2 text-sm'>{t('common.loading')}</span>
      </div>
    );
  }

  if (query.isError || !query.data) {
    return (
      <Alert variant='destructive' data-testid='mcp-load-failed'>
        <AlertCircle />
        <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
          <span>{t('system.mcp.loadFailed')}</span>
          <Button type='button' variant='outline' size='sm' onClick={() => void query.refetch()}>
            {t('common.buttons.retry')}
          </Button>
        </AlertDescription>
      </Alert>
    );
  }

  const settings = query.data;
  const formattedUpdatedAt = formatUpdatedAt(settings.updatedAt, i18n.language);

  const handleToggleEnabled = (checked: boolean) => {
    if (checked && !settings.hasToken) return;
    update.mutate({ enabled: checked });
  };

  const handleGenerateToken = (enableAfter: boolean) => {
    update.mutate(
      { generateToken: true, ...(enableAfter ? { enabled: true } : {}) },
      {
        onSuccess: (payload) => {
          setPlainToken(payload.plainToken ?? null);
          setTokenVisible(true);
          resetCurrentTokenCopyState();
          setRegenerateDialogOpen(false);
        },
      }
    );
  };

  const handleSaveCustomToken = (token: string, enableAfter: boolean) => {
    update.mutate(
      { token, ...(enableAfter ? { enabled: true } : {}) },
      {
        onSuccess: (payload) => {
          setPlainToken(payload.plainToken ?? token);
          setTokenVisible(true);
          resetCurrentTokenCopyState();
          setCustomDialogOpen(false);
        },
      }
    );
  };

  const handleClearToken = () => {
    update.mutate(
      { clearToken: true, enabled: false },
      {
        onSuccess: () => {
          setPlainToken(null);
          resetCurrentTokenCopyState();
          setClearDialogOpen(false);
        },
      }
    );
  };

  const handleCopyCurrentToken = async () => {
    if (!settings.hasToken || !settings.canCopyToken || fetchToken.isPending) return;

    let tokenToCopy = plainToken;
    if (!tokenToCopy) {
      try {
        tokenToCopy = await fetchToken.mutateAsync();
      } catch {
        return;
      }
      if (!tokenToCopy) {
        toast.error(t('system.mcp.token.unavailable'));
        return;
      }
      setTokenVisible(false);
      setPlainToken(tokenToCopy);
    }

    try {
      await copyTextToClipboard(tokenToCopy);
      toast.success(t('system.mcp.token.copied'));
      markCurrentTokenCopied();
    } catch {
      toast.error(t('common.errors.copyFailed'));
    }
  };

  return (
    <div className='space-y-8' data-testid='mcp-settings'>
      {/* 1. 服务状态与总开关 */}
      <section className='space-y-4'>
        <div className='flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between'>
          <div className='min-w-0 space-y-1'>
            <div className='flex flex-wrap items-center gap-2'>
              <h3 className='text-base font-semibold tracking-tight'>{t('system.mcp.title')}</h3>
              <Badge
                variant={settings.enabled ? 'default' : 'secondary'}
                className='h-5 px-2 text-xs font-normal'
                data-testid='mcp-status-badge'
              >
                {t(settings.enabled ? 'system.mcp.status.enabled' : 'system.mcp.status.disabled')}
              </Badge>
              <Tooltip>
                <TooltipTrigger asChild>
                  <button
                    type='button'
                    className='text-muted-foreground hover:text-foreground inline-flex items-center rounded-sm focus-visible:ring-2 focus-visible:outline-hidden'
                    aria-label={t('system.mcp.switch.hiddenHint')}
                  >
                    <HelpCircle className='h-3.5 w-3.5' />
                  </button>
                </TooltipTrigger>
                <TooltipContent side='top' className='max-w-xs'>
                  {t('system.mcp.switch.hiddenHint')}
                </TooltipContent>
              </Tooltip>
            </div>
            <p className='text-muted-foreground font-mono text-xs'>{appPath('/mcp')}</p>
          </div>

          <div className='flex items-center gap-3'>
            {!settings.hasToken && (
              <Button
                type='button'
                size='sm'
                disabled={update.isPending}
                onClick={() => handleGenerateToken(true)}
                data-testid='mcp-generate-and-enable-button'
              >
                {update.isPending ? <Loader2 className='mr-2 h-4 w-4 animate-spin' /> : <KeyRound className='mr-2 h-4 w-4' />}
                {t('system.mcp.actions.generateAndEnable')}
              </Button>
            )}
            <Tooltip>
              <TooltipTrigger asChild>
                <span className='inline-flex items-center'>
                  <Switch
                    id='mcp-server-enabled'
                    data-testid='mcp-enabled-switch'
                    checked={settings.enabled}
                    disabled={!settings.hasToken || update.isPending}
                    onCheckedChange={handleToggleEnabled}
                    aria-label={t('system.mcp.switch.label')}
                  />
                </span>
              </TooltipTrigger>
              {!settings.hasToken && <TooltipContent>{t('system.mcp.switch.tokenRequired')}</TooltipContent>}
            </Tooltip>
          </div>
        </div>
      </section>

      <Separator />

      {/* 2. 鉴权密钥 */}
      <section className='space-y-4'>
        <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
          <div className='space-y-1'>
            <h4 className='text-sm font-semibold'>{t('system.mcp.token.title')}</h4>
            {settings.hasToken ? (
              <div className='space-y-1'>
                <div className='flex flex-wrap items-center gap-x-4 gap-y-1 text-xs'>
                  <code className='bg-muted rounded px-2 py-0.5 font-mono text-xs' data-testid='mcp-token-preview'>
                    {settings.tokenPreview || '••••••••'}
                  </code>
                  {formattedUpdatedAt && (
                    <span className='text-muted-foreground font-mono tabular-nums'>
                      {t('system.mcp.token.updatedAt', { time: formattedUpdatedAt })}
                    </span>
                  )}
                </div>
                {!settings.canCopyToken && (
                  <p className='text-muted-foreground text-xs' data-testid='mcp-legacy-token-hint'>
                    {t('system.mcp.token.legacyCopyHint')}
                  </p>
                )}
              </div>
            ) : (
              <p className='text-muted-foreground text-sm' data-testid='mcp-token-empty'>
                {t('system.mcp.token.empty')}
              </p>
            )}
          </div>

          <div className='flex flex-wrap items-center gap-2'>
            {settings.hasToken && (
              <Button
                type='button'
                variant='outline'
                size='sm'
                disabled={!settings.canCopyToken || fetchToken.isPending || update.isPending}
                onClick={() => void handleCopyCurrentToken()}
                data-testid='mcp-copy-current-token'
              >
                {fetchToken.isPending ? (
                  <Loader2 className='mr-2 h-4 w-4 animate-spin' />
                ) : isCurrentTokenCopied ? (
                  <Check className='mr-2 h-4 w-4 text-emerald-600' />
                ) : (
                  <Copy className='mr-2 h-4 w-4' />
                )}
                {t(isCurrentTokenCopied ? 'system.mcp.actions.copied' : 'system.mcp.actions.copyToken')}
              </Button>
            )}
            {settings.hasToken ? (
              <AlertDialog open={regenerateDialogOpen} onOpenChange={setRegenerateDialogOpen}>
                <AlertDialogTrigger asChild>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    disabled={update.isPending}
                    data-testid='mcp-generate-token-button'
                  >
                    {update.isPending ? <Loader2 className='mr-2 h-4 w-4 animate-spin' /> : <RefreshCw className='mr-2 h-4 w-4' />}
                    {t('system.mcp.actions.regenerate')}
                  </Button>
                </AlertDialogTrigger>
                <AlertDialogContent>
                  <AlertDialogHeader>
                    <AlertDialogTitle>{t('system.mcp.regenerateConfirm.title')}</AlertDialogTitle>
                    <AlertDialogDescription>{t('system.mcp.regenerateConfirm.description')}</AlertDialogDescription>
                  </AlertDialogHeader>
                  <AlertDialogFooter>
                    <AlertDialogCancel>{t('common.buttons.cancel')}</AlertDialogCancel>
                    <AlertDialogAction
                      onClick={() => handleGenerateToken(false)}
                      disabled={update.isPending}
                      data-testid='mcp-regenerate-token-confirm'
                    >
                      {t('system.mcp.actions.regenerate')}
                    </AlertDialogAction>
                  </AlertDialogFooter>
                </AlertDialogContent>
              </AlertDialog>
            ) : (
              <Button
                type='button'
                variant='default'
                size='sm'
                disabled={update.isPending}
                onClick={() => handleGenerateToken(false)}
                data-testid='mcp-generate-token-button'
              >
                {update.isPending ? <Loader2 className='mr-2 h-4 w-4 animate-spin' /> : <RefreshCw className='mr-2 h-4 w-4' />}
                {t('system.mcp.actions.generate')}
              </Button>
            )}
            <Button
              type='button'
              variant='outline'
              size='sm'
              disabled={update.isPending}
              onClick={() => setCustomDialogOpen(true)}
              data-testid='mcp-custom-token-button'
            >
              {t('system.mcp.actions.customToken')}
            </Button>
            {settings.hasToken && (
              <AlertDialog open={clearDialogOpen} onOpenChange={setClearDialogOpen}>
                <AlertDialogTrigger asChild>
                  <Button
                    type='button'
                    variant='ghost'
                    size='sm'
                    className='text-destructive hover:text-destructive'
                    disabled={update.isPending}
                    data-testid='mcp-clear-token-button'
                  >
                    <Trash2 className='mr-1.5 h-4 w-4' />
                    {t('system.mcp.actions.clear')}
                  </Button>
                </AlertDialogTrigger>
                <AlertDialogContent>
                  <AlertDialogHeader>
                    <AlertDialogTitle>{t('system.mcp.clearConfirm.title')}</AlertDialogTitle>
                    <AlertDialogDescription>{t('system.mcp.clearConfirm.description')}</AlertDialogDescription>
                  </AlertDialogHeader>
                  <AlertDialogFooter>
                    <AlertDialogCancel>{t('common.buttons.cancel')}</AlertDialogCancel>
                    <AlertDialogAction
                      onClick={handleClearToken}
                      className='bg-destructive text-destructive-foreground hover:bg-destructive/90'
                      data-testid='mcp-clear-token-confirm'
                    >
                      {t('system.mcp.actions.clear')}
                    </AlertDialogAction>
                  </AlertDialogFooter>
                </AlertDialogContent>
              </AlertDialog>
            )}
          </div>
        </div>

        {/* 已加载明文密钥展示 */}
        {plainToken && (
          <div
            role='status'
            data-testid='mcp-plain-token-banner'
            className='space-y-3 rounded-lg border border-amber-300/70 bg-amber-50/70 p-4 dark:border-amber-700/60 dark:bg-amber-950/30'
          >
            <div className='flex items-start gap-2.5 text-sm text-amber-900 dark:text-amber-200'>
              <AlertTriangle className='mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400' />
              <span>{t('system.mcp.token.loadedHint')}</span>
            </div>
            <div className='flex flex-col gap-2 sm:flex-row sm:items-center'>
              <code
                data-testid='mcp-plain-token-value'
                className='bg-background/90 flex-1 overflow-x-auto rounded-md border px-3 py-2 font-mono text-xs break-all select-all'
              >
                {tokenVisible ? plainToken : maskPlainToken(plainToken)}
              </code>
              <div className='flex shrink-0 items-center gap-1.5'>
                <Button
                  type='button'
                  variant='outline'
                  size='icon'
                  className='h-8 w-8'
                  onClick={() => setTokenVisible((prev) => !prev)}
                  aria-label={t(tokenVisible ? 'system.mcp.actions.hideToken' : 'system.mcp.actions.showToken')}
                >
                  {tokenVisible ? <EyeOff className='h-4 w-4' /> : <Eye className='h-4 w-4' />}
                </Button>
                <Button type='button' variant='outline' size='sm' onClick={handleCopyPlainToken} data-testid='mcp-copy-plain-token'>
                  {isPlainTokenCopied ? <Check className='mr-1.5 h-4 w-4 text-emerald-600' /> : <Copy className='mr-1.5 h-4 w-4' />}
                  {t(isPlainTokenCopied ? 'system.mcp.actions.copied' : 'system.mcp.actions.copy')}
                </Button>
              </div>
            </div>
          </div>
        )}
      </section>

      <Separator />

      {/* 3. 客户端接入 */}
      <section className='space-y-4'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <h4 className='text-sm font-semibold'>{t('system.mcp.connect.title')}</h4>
          <Badge variant='outline' className='h-5 font-mono text-[11px] font-normal'>
            {t(plainToken ? 'system.mcp.connect.tokenInjected' : 'system.mcp.connect.tokenPlaceholder')}
          </Badge>
        </div>

        {/* 端点地址栏 */}
        <div className='flex items-center gap-2'>
          <div className='bg-muted/60 flex min-w-0 flex-1 items-center justify-between rounded-md border px-3 py-2'>
            <code className='truncate font-mono text-xs sm:text-sm' data-testid='mcp-endpoint-url'>
              {endpoint}
            </code>
          </div>
          <Button
            type='button'
            variant='outline'
            size='sm'
            className='shrink-0'
            onClick={handleCopyEndpoint}
            data-testid='mcp-copy-endpoint'
          >
            {isEndpointCopied ? <Check className='mr-1.5 h-4 w-4 text-emerald-600' /> : <Copy className='mr-1.5 h-4 w-4' />}
            {t(isEndpointCopied ? 'system.mcp.actions.copied' : 'system.mcp.actions.copy')}
          </Button>
        </div>

        {/* 主流客户端配置片段 */}
        <Tabs value={activeClientTab} onValueChange={(value) => setActiveClientTab(value as ClientTab)} className='w-full'>
          <TabsList className='w-full justify-start overflow-x-auto'>
            <TabsTrigger className='flex-none' value='claudeCode'>
              Claude Code
            </TabsTrigger>
            <TabsTrigger className='flex-none' value='opencode'>
              OpenCode
            </TabsTrigger>
            <TabsTrigger className='flex-none' value='cursor'>
              Cursor
            </TabsTrigger>
            <TabsTrigger className='flex-none' value='generic'>
              {t('system.mcp.clients.generic')}
            </TabsTrigger>
          </TabsList>

          {(['claudeCode', 'opencode', 'cursor', 'generic'] as const).map((tabKey) => {
            const snippet = snippets[tabKey];
            return (
              <TabsContent key={tabKey} value={tabKey} className='mt-3'>
                <MaskedCodeBlock displayCode={snippet.display} realCode={snippet.real} language={snippet.language}>
                  <MaskedCodeBlockCopyButton aria-label={t('system.mcp.actions.copy')} />
                </MaskedCodeBlock>
              </TabsContent>
            );
          })}
        </Tabs>

        {!plainToken && settings.hasToken && (
          <p className='text-muted-foreground text-xs'>
            {t(settings.canCopyToken ? 'system.mcp.connect.copyToEmbedHint' : 'system.mcp.connect.placeholderHint')}
          </p>
        )}
      </section>

      <Separator />

      {/* 4. 内置能力模块 */}
      <section className='space-y-3'>
        <h4 className='text-sm font-semibold'>{t('system.mcp.capabilities.title')}</h4>
        <dl className='grid gap-x-8 gap-y-3 sm:grid-cols-2'>
          {CAPABILITY_KEYS.map((key) => (
            <div key={key} className='space-y-0.5'>
              <dt className='text-sm font-medium'>{t(`system.mcp.capabilities.${key}.title`)}</dt>
              <dd className='text-muted-foreground text-xs'>{t(`system.mcp.capabilities.${key}.summary`)}</dd>
            </div>
          ))}
        </dl>
      </section>

      <CustomTokenDialog
        key={customDialogOpen ? 'open' : 'closed'}
        open={customDialogOpen}
        onOpenChange={setCustomDialogOpen}
        defaultEnable={!settings.enabled}
        isPending={update.isPending}
        onSubmit={handleSaveCustomToken}
      />
    </div>
  );
}

interface CustomTokenDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  defaultEnable: boolean;
  isPending: boolean;
  onSubmit: (token: string, enableAfter: boolean) => void;
}

function CustomTokenDialog({ open, onOpenChange, defaultEnable, isPending, onSubmit }: CustomTokenDialogProps) {
  const { t } = useTranslation();
  const [rawToken, setRawToken] = useState('');
  const [touched, setTouched] = useState(false);
  const [enableAfter, setEnableAfter] = useState(defaultEnable);
  const [showInput, setShowInput] = useState(false);

  const normalized = rawToken.trim();
  const bytes = utf8ByteLength(normalized);
  const issue = validateCustomToken(rawToken);
  const showError = touched && issue !== null;

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) {
      setRawToken('');
      setTouched(false);
      setShowInput(false);
    }
    onOpenChange(nextOpen);
  };

  const handleSubmit = (event: React.FormEvent) => {
    event.preventDefault();
    setTouched(true);
    if (issue) return;
    onSubmit(normalized, enableAfter);
  };

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className='sm:max-w-md'>
        <DialogHeader>
          <DialogTitle>{t('system.mcp.customDialog.title')}</DialogTitle>
        </DialogHeader>
        <form onSubmit={handleSubmit} className='space-y-4'>
          <div className='space-y-2'>
            <div className='flex items-center justify-between'>
              <Label htmlFor='mcp-custom-token-input'>{t('system.mcp.customDialog.label')}</Label>
              <span className='text-muted-foreground font-mono text-xs tabular-nums'>
                {bytes} / {MAX_TOKEN_BYTES} B
              </span>
            </div>
            <div className='relative'>
              <Input
                id='mcp-custom-token-input'
                data-testid='mcp-custom-token-input'
                type={showInput ? 'text' : 'password'}
                autoComplete='new-password'
                className='pr-9 font-mono text-sm'
                placeholder='axmcp_9fK2pL7vQx4mR8tW'
                value={rawToken}
                disabled={isPending}
                aria-invalid={showError}
                onChange={(event) => setRawToken(event.target.value)}
                onBlur={() => setTouched(true)}
              />
              <Button
                type='button'
                variant='ghost'
                size='icon'
                className='absolute top-1/2 right-1 h-7 w-7 -translate-y-1/2'
                onClick={() => setShowInput((prev) => !prev)}
                aria-label={t(showInput ? 'system.mcp.actions.hideToken' : 'system.mcp.actions.showToken')}
              >
                {showInput ? <EyeOff className='h-4 w-4' /> : <Eye className='h-4 w-4' />}
              </Button>
            </div>
            {showError && (
              <p role='alert' className='text-destructive text-xs' data-testid='mcp-custom-token-error'>
                {t(`system.mcp.validation.${issue}`)}
              </p>
            )}
          </div>

          {defaultEnable && (
            <div className='flex items-center justify-between gap-4'>
              <Label htmlFor='mcp-custom-enable-switch' className='text-sm font-normal'>
                {t('system.mcp.customDialog.enableImmediately')}
              </Label>
              <Switch
                id='mcp-custom-enable-switch'
                checked={enableAfter}
                disabled={isPending}
                onCheckedChange={setEnableAfter}
              />
            </div>
          )}

          <DialogFooter>
            <Button type='button' variant='outline' disabled={isPending} onClick={() => handleOpenChange(false)}>
              {t('common.buttons.cancel')}
            </Button>
            <Button type='submit' disabled={isPending || (touched && issue !== null)} data-testid='mcp-custom-token-submit'>
              {isPending && <Loader2 className='mr-2 h-4 w-4 animate-spin' />}
              {t('common.buttons.save')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
