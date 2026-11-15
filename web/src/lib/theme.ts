/**
 * 外观偏好控制器（跟随系统 / 浅色 / 深色）
 * ---------------------------------------------------------------------------
 * 分工：Layout.astro <head> 里的 is:inline 引导脚本只负责「首次绘制前」写好
 * html[data-theme] 和 theme-color，避免深色用户看到闪白；本模块在 DOM 就绪后
 * 接管交互、持久化、系统偏好变化与跨标签同步。两处共用同一个 localStorage
 * key，改动时必须一起改（引导脚本无法 import 模块）。
 *
 * CSS 侧：深色值只在 global.css §1.1 定义一次；§1.2 处理手动深色，§1.3
 * 处理「跟随系统」与「禁用 JS」的降级路径。
 */

const STORAGE_KEY = 'blogroam:theme';

type Pref = 'system' | 'light' | 'dark';
type Mode = 'light' | 'dark';

/** 页头按钮的循环顺序：默认 system 的读者点第一下就进深色，立刻有视觉反馈。 */
const CYCLE: Pref[] = ['system', 'dark', 'light'];

const LABEL: Record<Pref, string> = {
  system: '跟随系统',
  light: '浅色',
  dark: '深色',
};

function isPref(value: string | null): value is Pref {
  return value === 'system' || value === 'light' || value === 'dark';
}

function readPref(): Pref {
  try {
    const saved = window.localStorage.getItem(STORAGE_KEY);
    if (isPref(saved)) return saved;
  } catch {
    // Safari 隐私模式 / 站点数据被禁用：本次会话仍可切换，只是不持久化。
  }
  return 'system';
}

function writePref(pref: Pref): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, pref);
  } catch {
    // 同上：存储不可用时静默降级，不打断切换。
  }
}

function effectiveMode(pref: Pref): Mode {
  if (pref !== 'system') return pref;
  return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

/** 颜色取自引导脚本缓存的 head meta 值，本模块不重复抄一份色值。 */
function syncThemeColor(root: HTMLElement, mode: Mode): void {
  const meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]:not([media])');
  const color = mode === 'dark' ? root.dataset.themeColorDark : root.dataset.themeColorLight;
  if (meta && color) meta.content = color;
}

export function initTheme(): void {
  const root = document.documentElement;
  const toggles = Array.from(document.querySelectorAll<HTMLButtonElement>('[data-theme-toggle]'));
  const choices = Array.from(document.querySelectorAll<HTMLButtonElement>('[data-theme-choice]'));
  // 前台 .appearance-options 与后台 .console-appearance-options 是两套独立
  // 布局类名，但测量算法只有这一份（SHAPE_SCALING.md §4）：后台高亮块同样
  // 消费 --appearance-indicator-*，首次无动画落位共用 is-ready 门控。
  const choiceGroups = Array.from(
    document.querySelectorAll<HTMLElement>('.appearance-options, .console-appearance-options')
  );
  const announcer = document.getElementById('theme-announce');

  let pref = readPref();

  function syncChoiceIndicators(): void {
    for (const group of choiceGroups) {
      const selected = group.querySelector<HTMLButtonElement>('[data-theme-choice][aria-pressed="true"]');
      if (!selected) continue;

      const groupRect = group.getBoundingClientRect();
      const selectedRect = selected.getBoundingClientRect();
      group.style.setProperty('--appearance-indicator-x', `${selectedRect.left - groupRect.left - group.clientLeft}px`);
      group.style.setProperty('--appearance-indicator-width', `${selectedRect.width}px`);

      if (!group.classList.contains('is-ready')) {
        // 首次先无动画落位，再启用过渡，避免载入时指示器从左侧滑入。
        void group.offsetWidth;
        group.classList.add('is-ready');
      }
    }
  }

  /** 把偏好投影到 DOM：令牌、状态栏颜色、两组控件的标签与选中态。 */
  function paint(announce: boolean): void {
    const mode = effectiveMode(pref);
    root.setAttribute('data-theme', pref);
    syncThemeColor(root, mode);

    const next = CYCLE[(CYCLE.indexOf(pref) + 1) % CYCLE.length];
    const label = `外观：${LABEL[pref]}（当前${mode === 'dark' ? '深色' : '浅色'}），点击切换为${LABEL[next]}`;
    for (const btn of toggles) {
      // 图标由 CSS 按实际生效外观决定，这里只同步无障碍名称与提示语。
      btn.setAttribute('aria-label', label);
      btn.title = label;
    }
    for (const btn of choices) {
      btn.setAttribute('aria-pressed', String(btn.dataset.themeChoice === pref));
    }
    syncChoiceIndicators();
    // aria-label 变化本身不一定被读屏器播报，用独立 live region 明确告知。
    if (announce && announcer) announcer.textContent = `外观已切换为${LABEL[pref]}`;
  }

  function apply(value: Pref): void {
    if (value === pref) return; // 点已选中项：无变化，也不播报
    pref = value;
    writePref(pref);
    paint(true);
  }

  for (const btn of toggles) {
    btn.addEventListener('click', () => apply(CYCLE[(CYCLE.indexOf(pref) + 1) % CYCLE.length]));
  }
  for (const btn of choices) {
    btn.addEventListener('click', () => {
      const value = btn.dataset.themeChoice ?? null;
      if (isPref(value)) apply(value);
    });
  }

  // 跟随系统时，系统主题在后台变化也要更新状态栏颜色、图标与提示文案；
  // 显式选了浅/深的用户不受影响（CSS 已用 data-theme 排除媒体查询）。
  const mq = window.matchMedia('(prefers-color-scheme: dark)');
  const onSystemChange = () => {
    if (pref === 'system') paint(false);
  };
  if (typeof mq.addEventListener === 'function') {
    mq.addEventListener('change', onSystemChange);
  } else {
    mq.addListener(onSystemChange); // 旧版 Safari
  }

  // 另一标签改了偏好：同步过来，但不回写 localStorage，避免 storage 事件回声。
  window.addEventListener('storage', (event) => {
    if (event.key !== STORAGE_KEY) return;
    pref = isPref(event.newValue) ? event.newValue : 'system';
    paint(false);
  });

  window.addEventListener('resize', syncChoiceIndicators);

  // bfcache 恢复不重跑模块脚本，重新读一次存储，防会话期间偏好已在别处改变。
  window.addEventListener('pageshow', (event) => {
    if (!event.persisted) return;
    pref = readPref();
    paint(false);
  });

  paint(false);
}
