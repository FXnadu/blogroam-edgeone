export const MAX_BLOG_TAGS = 6;
export const MAX_BLOG_TAG_RUNES = 40;

export const BLOG_TAG_PRESETS: readonly string[] = [
  '技术',
  '前端',
  '后端',
  'Go',
  '人工智能',
  '独立开发',
  '设计',
  '摄影',
  '阅读',
  '旅行',
  '随笔',
  '生活记录',
];

export interface BlogTagsInputController {
  getValue(): string;
  setValue(raw: string): void;
  focus(): void;
}

const mountedInputs = new WeakMap<HTMLElement, BlogTagsInputController>();

/** 按后端接受的分隔符拆分，并按完全同值保序去重。 */
export function splitBlogTags(raw: string): string[] {
  const tags: string[] = [];
  const seen = new Set<string>();

  for (const tag of raw.split(/[,，、;；\s]+/)) {
    if (!tag || seen.has(tag)) continue;
    seen.add(tag);
    tags.push(tag);
  }

  return tags;
}

export function blogTagsError(raw: string): string | null {
  const tags = splitBlogTags(raw);
  if (tags.length > MAX_BLOG_TAGS) return `最多添加 ${MAX_BLOG_TAGS} 个标签`;
  if (tags.some((tag) => [...tag].length > MAX_BLOG_TAG_RUNES)) {
    return `单个标签最多 ${MAX_BLOG_TAG_RUNES} 个字符`;
  }
  return null;
}

export function mountBlogTagsInput(host: HTMLElement): BlogTagsInputController {
  const mounted = mountedInputs.get(host);
  if (mounted) return mounted;

  const hiddenInput = host.querySelector<HTMLInputElement>(
    'input[type="hidden"][name="blog_tags"]',
  );
  if (!hiddenInput) throw new Error('博客标签控件缺少 name="blog_tags" 的隐藏输入框');
  const hidden: HTMLInputElement = hiddenInput;

  const chips = document.createElement('div');
  chips.className = 'blog-tags-input__chips';
  chips.setAttribute('aria-label', '已选标签');

  const presets = document.createElement('div');
  presets.className = 'blog-tags-input__presets';
  presets.setAttribute('aria-label', '常用标签');

  const entry = document.createElement('div');
  entry.className = 'blog-tags-input__entry';

  const input = document.createElement('input');
  input.type = 'text';
  input.className = 'search-input blog-tags-input__field';
  input.autocomplete = 'off';
  input.placeholder = '自定义标签，可用逗号分隔';
  input.setAttribute('aria-label', '自定义博客标签');

  const addButton = document.createElement('button');
  addButton.type = 'button';
  addButton.className = 'btn blog-tags-input__add';
  addButton.textContent = '添加';

  entry.append(input, addButton);

  const meta = document.createElement('div');
  meta.className = 'blog-tags-input__meta';

  const hint = document.createElement('span');
  hint.textContent = '点选常用标签，或输入后回车添加';

  const count = document.createElement('span');
  count.className = 'blog-tags-input__count';
  count.setAttribute('aria-live', 'polite');
  count.setAttribute('aria-label', '已选标签数量');

  meta.append(hint, count);

  const error = document.createElement('p');
  error.className = 'blog-tags-input__error';
  error.setAttribute('role', 'alert');
  error.hidden = true;

  host.append(chips, presets, entry, meta, error);

  let tags: string[] = [];
  const presetButtons = new Map<string, HTMLButtonElement>();

  function showError(message: string | null): void {
    error.textContent = message ?? '';
    error.hidden = message === null;
  }

  function removeTag(tag: string): void {
    tags = tags.filter((item) => item !== tag);
    render();
    showError(blogTagsError(tags.join(',')));
  }

  function render(): void {
    hidden.value = tags.join(',');
    count.textContent = `${tags.length}/${MAX_BLOG_TAGS}`;

    const fragment = document.createDocumentFragment();
    for (const tag of tags) {
      const chip = document.createElement('span');
      chip.className = 'blog-tags-input__chip';

      const label = document.createElement('span');
      label.className = 'blog-tags-input__chip-label';
      label.textContent = tag;

      const removeButton = document.createElement('button');
      removeButton.type = 'button';
      removeButton.className = 'blog-tags-input__remove';
      removeButton.setAttribute('aria-label', `删除标签 ${tag}`);
      removeButton.textContent = '×';
      removeButton.addEventListener('click', () => removeTag(tag));

      chip.append(label, removeButton);
      fragment.append(chip);
    }
    chips.replaceChildren(fragment);

    for (const [preset, button] of presetButtons) {
      const isActive = tags.includes(preset);
      button.classList.toggle('is-active', isActive);
      button.setAttribute('aria-pressed', String(isActive));
    }
  }

  function setValue(raw: string): void {
    tags = splitBlogTags(raw);
    render();
    showError(blogTagsError(raw));
  }

  function addCustomTags(): void {
    const additions = splitBlogTags(input.value);
    if (additions.length === 0) {
      showError('请输入要添加的标签');
      return;
    }

    const additionError = blogTagsError(input.value);
    if (additionError) {
      showError(additionError);
      return;
    }

    const duplicate = additions.find((tag) => tags.includes(tag));
    if (duplicate) {
      showError(`标签“${duplicate}”已存在`);
      return;
    }

    const nextTags = [...tags, ...additions];
    const nextError = blogTagsError(nextTags.join(','));
    if (nextError) {
      showError(nextError);
      return;
    }

    tags = nextTags;
    input.value = '';
    render();
    showError(null);
  }

  for (const preset of BLOG_TAG_PRESETS) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'tag-chip blog-tags-input__preset';
    button.textContent = preset;
    button.setAttribute('aria-pressed', 'false');
    button.addEventListener('click', () => {
      if (tags.includes(preset)) {
        removeTag(preset);
      } else {
        const nextTags = [...tags, preset];
        const nextError = blogTagsError(nextTags.join(','));
        if (nextError) {
          showError(nextError);
          return;
        }
        tags = nextTags;
        render();
        showError(null);
      }
    });
    presetButtons.set(preset, button);
    presets.append(button);
  }

  input.addEventListener('input', () => showError(null));
  input.addEventListener('keydown', (event) => {
    if (event.key !== 'Enter' || event.isComposing) return;
    event.preventDefault();
    addCustomTags();
  });
  addButton.addEventListener('click', addCustomTags);

  const form = host.closest('form');
  form?.addEventListener('reset', () => {
    queueMicrotask(() => setValue(hidden.value));
  });

  const controller: BlogTagsInputController = {
    getValue: () => tags.join(','),
    setValue,
    focus: () => input.focus(),
  };
  mountedInputs.set(host, controller);
  setValue(hidden.value);
  return controller;
}

export function mountBlogTagsInputs(scope: ParentNode): void {
  if (scope instanceof Element && scope.matches('[data-blog-tags-input]')) {
    mountBlogTagsInput(scope as HTMLElement);
  }
  scope
    .querySelectorAll<HTMLElement>('[data-blog-tags-input]')
    .forEach((host) => mountBlogTagsInput(host));
}
