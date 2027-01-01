/**
MIT License

Copyright (c) 2025 Leonardo Montini

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
 */
import { useEffect, useMemo, useRef, useState } from 'react';
import { Command as CommandPrimitive } from 'cmdk';
import { Check } from 'lucide-react';
import { cn } from '@/lib/utils';
import { Command, CommandEmpty, CommandGroup, CommandItem, CommandList } from './ui/command';
import { Input } from './ui/input';
import { Popover, PopoverAnchor, PopoverContent } from './ui/popover';
import { Skeleton } from './ui/skeleton';

const MAX_DISPLAY = 100;

function findMatchingOption<T extends string>(items: { value: T; label: string }[], raw: string) {
  const exact = items.find((it) => it.value === raw || it.label === raw);
  if (exact) return exact;

  const trimmed = raw.trim().toLowerCase();
  if (!trimmed) return undefined;

  const matches = items.filter((it) => it.value.toLowerCase() === trimmed || it.label.toLowerCase() === trimmed);
  return matches.length === 1 ? matches[0] : undefined;
}

type Props<T extends string> = {
  selectedValue: T;
  onSelectedValueChange: (value: T) => void;
  searchValue: string;
  onSearchValueChange: (value: string) => void;
  items: { value: T; label: string }[];
  isLoading?: boolean;
  emptyMessage?: string;
  placeholder?: string;
  /** 指定 Popover Portal 的容器元素，用于解决在 Dialog 内无法滚动的问题 */
  portalContainer?: HTMLElement | null;
  /** Pass a keydown handler through to the underlying input (e.g. for Enter-to-submit). */
  onKeyDown?: React.KeyboardEventHandler<HTMLInputElement>;
};

export function AutoComplete<T extends string>({
  selectedValue,
  onSelectedValueChange,
  searchValue,
  onSearchValueChange,
  items,
  isLoading,
  emptyMessage = 'No items.',
  placeholder = 'Search...',
  portalContainer,
  onKeyDown,
}: Props<T>) {
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(0);
  const itemRefs = useRef<(HTMLDivElement | null)[]>([]);

  const labels = useMemo(
    () =>
      items.reduce(
        (acc, item) => {
          acc[item.value] = item.label;
          return acc;
        },
        {} as Record<string, string>
      ),
    [items]
  );

  const onInputBlur = (e: React.FocusEvent<HTMLInputElement>) => {
    // Don't reset if clicking on the command list
    if (e.relatedTarget?.hasAttribute('cmdk-list')) {
      return;
    }
    // If searchValue is empty, clear the selected value
    if (searchValue === '') {
      onSelectedValueChange('' as T);
      return;
    }
    const matched = findMatchingOption(items, searchValue);
    if (matched) {
      if (matched.value !== selectedValue || matched.label !== searchValue) {
        onSelectedValueChange(matched.value);
        if (matched.label !== searchValue) {
          onSearchValueChange(matched.label);
        }
      }
      return;
    }
    // Keep the current search value as the selected value for custom inputs
    if (labels[selectedValue] !== searchValue) {
      onSelectedValueChange(searchValue as T);
    }
  };

  const filtered = useMemo(() => {
    if (!searchValue) return items.slice(0, MAX_DISPLAY);
    const q = searchValue.toLowerCase();
    const result: typeof items = [];
    for (const it of items) {
      if (it.label.toLowerCase().includes(q) || it.value.toLowerCase().includes(q)) {
        result.push(it);
        if (result.length >= MAX_DISPLAY) break;
      }
    }
    return result;
  }, [items, searchValue]);

  const filteredCount = filtered.length;
  const filteredValuesKey = useMemo(() => filtered.map((it) => it.value).join('\0'), [filtered]);

  useEffect(() => {
    if (!open || filteredCount === 0) {
      setActiveIndex(0);
      return;
    }
    const values = filteredValuesKey.split('\0');
    const selectedIndex = selectedValue ? values.indexOf(selectedValue) : -1;
    setActiveIndex(selectedIndex >= 0 ? selectedIndex : 0);
  }, [open, searchValue, filteredCount, filteredValuesKey, selectedValue]);

  const onSelectItem = (inputValue: string) => {
    const item = items.find((it) => it.value === inputValue);
    onSelectedValueChange((item?.value ?? inputValue) as T);
    onSearchValueChange(item?.label ?? inputValue);
    setOpen(false);
  };

  const moveActiveIndex = (delta: number) => {
    const next = (activeIndex + delta + filtered.length) % filtered.length;
    setActiveIndex(next);
    itemRefs.current[next]?.scrollIntoView({ block: 'nearest' });
  };

  const handleInputKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape') {
      setOpen(false);
      onKeyDown?.(e);
      return;
    }
    if (open && filtered.length > 0) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        moveActiveIndex(1);
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        moveActiveIndex(-1);
        return;
      }
      if (e.key === 'Enter') {
        if (e.nativeEvent.isComposing) return;
        e.preventDefault();
        const target = filtered[activeIndex] ?? filtered[0];
        if (target) onSelectItem(target.value);
        return;
      }
    }
    setOpen(true);
    onKeyDown?.(e);
  };

  return (
    <div className='flex w-full items-center'>
      <Popover open={open} onOpenChange={setOpen}>
        <Command shouldFilter={false} value='' disablePointerSelection className='flex-1 bg-transparent'>
          <PopoverAnchor asChild>
            <CommandPrimitive.Input
              asChild
              value={searchValue}
              onValueChange={onSearchValueChange}
              onKeyDown={handleInputKeyDown}
              onMouseDown={() => setOpen((open) => !!searchValue || !open)}
              onFocus={() => setOpen(true)}
              onBlur={onInputBlur}
            >
              <Input placeholder={placeholder} className='w-full' />
            </CommandPrimitive.Input>
          </PopoverAnchor>
          {!open && <CommandList aria-hidden='true' className='hidden' />}
          <PopoverContent
            onOpenAutoFocus={(e) => e.preventDefault()}
            onInteractOutside={(e) => {
              if (e.target instanceof Element && e.target.hasAttribute('cmdk-input')) {
                e.preventDefault();
              }
            }}
            className='w-[var(--radix-popover-trigger-width)] max-w-[var(--radix-popover-trigger-width)] p-0'
            container={portalContainer}
          >
            <CommandList>
              {isLoading && (
                <CommandPrimitive.Loading>
                  <div className='p-1'>
                    <Skeleton className='h-6 w-full' />
                  </div>
                </CommandPrimitive.Loading>
              )}
              {filtered.length > 0 && !isLoading ? (
                <CommandGroup>
                  {filtered.map((option, index) => (
                    <CommandItem
                      key={option.value}
                      ref={(el) => {
                        itemRefs.current[index] = el;
                      }}
                      value={option.value}
                      onMouseDown={(e) => e.preventDefault()}
                      onMouseEnter={() => setActiveIndex(index)}
                      onSelect={() => onSelectItem(option.value)}
                      className={cn('w-full max-w-full min-w-0', activeIndex === index && 'bg-accent text-accent-foreground')}
                    >
                      <Check className={cn('mr-2 h-4 w-4', selectedValue === option.value ? 'opacity-100' : 'opacity-0')} />
                      <span className='min-w-0 flex-1 truncate'>{option.label}</span>
                    </CommandItem>
                  ))}
                </CommandGroup>
              ) : null}
              {!isLoading ? <CommandEmpty>{emptyMessage ?? 'No items.'}</CommandEmpty> : null}
            </CommandList>
          </PopoverContent>
        </Command>
      </Popover>
    </div>
  );
}
