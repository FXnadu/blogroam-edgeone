export function formatRelativeTime(iso: string | null): string {
  if (!iso) return '未知时间';
  const date = new Date(iso);
  const now = new Date();
  const diff = now.getTime() - date.getTime();
  const seconds = Math.floor(diff / 1000);
  const minutes = Math.floor(seconds / 60);
  const hours = Math.floor(minutes / 60);
  const days = Math.floor(hours / 24);

  if (seconds < 60) return '刚刚';
  if (minutes < 60) return `${minutes} 分钟前`;
  if (hours < 24) return `${hours} 小时前`;
  if (days < 30) return `${days} 天前`;
  return formatDate(iso);
}

export function formatDate(iso: string | null): string {
  if (!iso) return '未知时间';
  const date = new Date(iso);
  return date.toLocaleDateString('zh-CN', {
    year: 'numeric',
    month: 'long',
    day: 'numeric',
  });
}

function beijingDateString(date: Date = new Date()): string {
  return date.toLocaleDateString('sv', { timeZone: 'Asia/Shanghai' });
}

export function formatDayGroup(dayGroup: string): string {
  const today = beijingDateString();
  const yesterday = beijingDateString(new Date(Date.now() - 86400000));
  if (dayGroup === today) return '今天';
  if (dayGroup === yesterday) return '昨天';
  const date = new Date(dayGroup);
  return date.toLocaleDateString('zh-CN', {
    month: 'long',
    day: 'numeric',
  });
}

const WEEKDAYS = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];

/** 分组日期的副标签，形如「11 月 13 日 · 周五」。 */
export function formatDayMeta(dayGroup: string): string {
  const weekday = formatDayWeekday(dayGroup);
  const [y, m, d] = dayGroup.split('-');
  if (!y || !m || !d) return weekday;
  return `${Number(m)} 月 ${Number(d)} 日${weekday ? ` · ${weekday}` : ''}`;
}

/** 只取星期，形如「周五」。分组标题本身已是日期时用它避免重复。 */
export function formatDayWeekday(dayGroup: string): string {
  const [y, m, d] = dayGroup.split('-');
  if (!y || !m || !d) return '';
  return WEEKDAYS[new Date(Date.UTC(Number(y), Number(m) - 1, Number(d))).getUTCDay()] ?? '';
}
