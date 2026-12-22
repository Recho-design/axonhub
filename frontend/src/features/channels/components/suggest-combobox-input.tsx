// 职责: 提供支持下拉联想建议与自由输入的轻量级 Combobox 输入组件。
// 关联文件:
//   frontend/src/components/ui/popover.tsx
//   frontend/src/components/ui/command.tsx
//   frontend/src/components/ui/input.tsx
//   frontend/src/features/channels/components/override-operation-rows.tsx
//   frontend/src/features/channels/components/override-condition-editor.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-ui.md
// 注意事项:
//   在 Dialog 内使用时需透传 portalContainer，避免 Popover 滚轮与层级异常。
import { useMemo, useState } from 'react';
import { Check, ChevronsUpDown } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Command, CommandGroup, CommandItem, CommandList } from '@/components/ui/command';
import { Input } from '@/components/ui/input';
import { Popover, PopoverAnchor, PopoverContent } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

export interface ComboboxSuggestion {
  value: string;
  label?: string;
  description?: string;
}

interface SuggestComboboxInputProps {
  value: string;
  onChange: (value: string) => void;
  suggestions: ComboboxSuggestion[];
  placeholder?: string;
  disabled?: boolean;
  className?: string;
  inputClassName?: string;
  ariaLabel?: string;
  ariaInvalid?: boolean;
  dataTestId?: string;
  portalContainer?: HTMLElement | null;
  emptySuggestionsLabel?: string;
}

const MAX_VISIBLE_SUGGESTIONS = 80;

export function SuggestComboboxInput({
  value,
  onChange,
  suggestions,
  placeholder,
  disabled,
  className,
  inputClassName,
  ariaLabel,
  ariaInvalid,
  dataTestId,
  portalContainer,
  emptySuggestionsLabel,
}: SuggestComboboxInputProps) {
  const [open, setOpen] = useState(false);

  const filtered = useMemo(() => {
    const query = value.trim().toLowerCase();
    if (!query) {
      return suggestions.slice(0, MAX_VISIBLE_SUGGESTIONS);
    }
    const result: ComboboxSuggestion[] = [];
    for (const item of suggestions) {
      const hayValue = item.value.toLowerCase();
      const hayLabel = (item.label || '').toLowerCase();
      const hayDesc = (item.description || '').toLowerCase();
      if (hayValue.includes(query) || hayLabel.includes(query) || hayDesc.includes(query)) {
        result.push(item);
        if (result.length >= MAX_VISIBLE_SUGGESTIONS) break;
      }
    }
    return result;
  }, [suggestions, value]);

  const hasSuggestions = suggestions.length > 0;

  if (!hasSuggestions) {
    return (
      <Input
        data-testid={dataTestId}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        disabled={disabled}
        aria-label={ariaLabel}
        aria-invalid={ariaInvalid}
        className={cn(inputClassName, className)}
      />
    );
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverAnchor asChild>
        <div className={cn('relative flex w-full min-w-0 items-center', className)}>
          <Input
            data-testid={dataTestId}
            value={value}
            onChange={(e) => {
              onChange(e.target.value);
              if (!open) setOpen(true);
            }}
            onFocus={() => setOpen(true)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                setOpen(false);
              } else if (e.key === 'ArrowDown' && !open) {
                setOpen(true);
              }
            }}
            placeholder={placeholder}
            disabled={disabled}
            aria-label={ariaLabel}
            aria-invalid={ariaInvalid}
            className={cn('w-full pr-8', inputClassName)}
          />
          <Button
            type='button'
            variant='ghost'
            size='icon'
            tabIndex={-1}
            disabled={disabled}
            aria-label={ariaLabel}
            onMouseDown={(e) => {
              e.preventDefault();
              setOpen((prev) => !prev);
            }}
            className='text-muted-foreground hover:text-foreground absolute right-0.5 h-7 w-7'
          >
            <ChevronsUpDown className='h-3.5 w-3.5 opacity-60' />
          </Button>
        </div>
      </PopoverAnchor>
      <PopoverContent
        align='start'
        sideOffset={4}
        container={portalContainer}
        onOpenAutoFocus={(e) => e.preventDefault()}
        className='w-max max-w-[min(420px,90vw)] min-w-[var(--radix-popover-trigger-width)] p-0'
      >
        <Command shouldFilter={false}>
          <CommandList className='max-h-60'>
            {filtered.length > 0 ? (
              <CommandGroup>
                {filtered.map((item) => {
                  const selected = value === item.value;
                  return (
                    <CommandItem
                      key={item.value}
                      value={item.value}
                      onMouseDown={(e) => e.preventDefault()}
                      onSelect={() => {
                        onChange(item.value);
                        setOpen(false);
                      }}
                      className='flex items-start gap-2 py-1.5'
                    >
                      <Check className={cn('mt-0.5 h-3.5 w-3.5 shrink-0', selected ? 'opacity-100' : 'opacity-0')} />
                      <div className='min-w-0 flex-1'>
                        <div className='truncate font-mono text-xs'>{item.label || item.value}</div>
                        {item.description ? (
                          <div className='text-muted-foreground truncate text-[11px]'>{item.description}</div>
                        ) : null}
                      </div>
                    </CommandItem>
                  );
                })}
              </CommandGroup>
            ) : emptySuggestionsLabel ? (
              <div className='text-muted-foreground px-3 py-2 text-xs'>{emptySuggestionsLabel}</div>
            ) : null}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
