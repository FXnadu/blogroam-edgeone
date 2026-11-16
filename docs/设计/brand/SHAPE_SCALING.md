# 形状延展与选中指示器算法

> 适用于把三套母形（A 收角方形 / B 上窄梯形 / C 自由卵石）放到尺寸不一的容器里，
> 以及给任意一组按钮做「高亮块跟随选中项」的滑动指示器。
> 母形参数见 [LOGO_DESIGN.md](LOGO_DESIGN.md)，本文只讲适配与测量。

## 1. 核心约束：母形只平移、等比缩放，不非等比拉伸

圆润母形的视觉全部依赖两个量：**圆角半径**和**斜边/曲边角度**。
一旦容器宽高比与母形不一致，任何非等比缩放都会同时破坏这两者。

- 圆角被拉成椭圆，小尺寸下看起来像被压扁的胶囊。
- 斜边角度被改变，与外层容器的斜边不再平行，出现「歪」的观感。
- 容器越宽，误差越大。同一个写法在 44px 按钮上勉强能看，在 68px 按钮上就明显跑偏。

## 2. 三种可用的延展方式

| 方式 | 实现 | 几何是否失真 | 适用场景 |
| --- | --- | --- | --- |
| 等比遮罩 | `mask-size: contain` | 不失真 | 容器接近正方形，且允许四周留白 |
| 三片式遮罩 | 固定端帽 + 直线中段 | 不失真 | 需要保持自定义轮廓，且要铺满整个容器 |
| 真变形 | `transform: skewX()` + `border-radius` | 不失真 | 平行四边形类形态，容器宽高比变化大 |

### 2.1 等比遮罩（`contain`）

```css
.tag-chip::before {
  width: 8px;
  height: 8px;
  background: currentColor;
  -webkit-mask: var(--shape-b) center / contain no-repeat;
  mask: var(--shape-b) center / contain no-repeat;
}
```

遮罩按 30×30 母版等比缩放进容器，母形完整可见。
代价是容器必须接近正方形，否则图形与容器之间会空出不等边距。

### 2.2 三片式遮罩（端帽 + 中段）

需要把母形横向拉长、又不许变形时，不要删掉中间部分，而是**把母形切成左端帽、直线中段、右端帽**三段，只延长中段。

```css
.element::before {
  -webkit-mask-image: var(--shape-left-cap), linear-gradient(#000 0 0), var(--shape-right-cap);
  mask-image: var(--shape-left-cap), linear-gradient(#000 0 0), var(--shape-right-cap);
  -webkit-mask-position: 0 0, var(--cap) 0, 100% 0;
  mask-position: 0 0, var(--cap) 0, 100% 0;
  -webkit-mask-size: var(--cap) 100%,
    calc(100% - var(--cap) - var(--cap)) 100%,
    var(--cap) 100%;
  mask-size: var(--cap) 100%,
    calc(100% - var(--cap) - var(--cap)) 100%,
    var(--cap) 100%;
  -webkit-mask-repeat: no-repeat;
  mask-repeat: no-repeat;
}
```

- 两个端帽各取母形的一段 viewBox，宽度固定为 `--cap`。
- 中段只是一块纯色渐变，宽度随容器伸缩。
- 前提：母形左右有足够长的直边，否则端帽接缝会落在曲面上，出现折角。

### 2.3 真变形（推荐用于平行四边形类控件）

几何由 `skewX` 生成，斜边天生是平行线，圆角由 `border-radius` 独立控制，二者互不干扰。

```css
/* 外层容器：一个圆角平行四边形 */
.appearance-options::after {
  content: '';
  position: absolute;
  inset: 0;
  z-index: -1;
  border: 1px solid var(--line);
  border-radius: 12px 12px 10.5px 12px;
  background: var(--surface);
  transform: skewX(-5deg);
  pointer-events: none;
}

/* 选中高亮：同角度、同圆角，所以斜边始终与外框平行 */
.appearance-options::before {
  top: 3px;
  bottom: 3px;
  width: var(--appearance-indicator-width, 0px);
  border-radius: 10px 10px 9px 10px;
  transform: translateX(var(--appearance-indicator-x, 0px)) skewX(-5deg);
}
```

三个选项共用同一套 `skewX(-5deg)`，切换时形状不变、只有位移，视觉最稳定。

### 2.4 斜边与竖直边界之间必然存在间距差

错切是仿射变换：上下两条边保持水平，长度不变，但整体沿水平方向平移，因此形成平行四边形。这意味着——

- 上下间距恒定：水平边对水平边，任何高度都相等。
- 左右间距随高度线性变化：斜边对竖直边（按钮、文字），同一高度上左侧间隙增、右侧间隙减。
- 同一侧斜边的上下端差值为 `高度 × tan(倾角)`。高亮高度 `25.2px` 时，`8°` 对应 `3.5px`，`5°` 对应 `2.2px`，即上下各偏 `1.1px`。

这个差值与圆角半径无关，调 `border-radius` 无法消除。可行的处理只有三种：

1. 降低倾角，差值按 `tan` 等比缩小。
2. 加大左右间隙基数，让差值占比变小。
3. 内部高亮不做倾斜，只让外层倾斜——间距绝对均匀，但会失去内部斜边形态。

**但这三种都不是间距不均的主因。** 更常见的问题是左右内边距大于上下内边距：容器 `padding: 3px 10px` 时，上下间隙 3px、左右间隙 8px，视觉上高亮块像被左右推开了。此时应让高亮与选项等宽等高，四周内缩取同一个值（当前为 `3px`），斜边的 ±1.1px 才不会被放大成"前面空隙特别大"。

## 3. 反面写法：`mask-size: 100% 100%`

```css
/* 不要这样写 */
mask: var(--shape) center / 100% 100% no-repeat;
```

`100% 100%` 会把 30×24 的视觉框按容器实际宽高做非等比映射：

- 「跟随系统」按钮最宽，斜边被拉成约 20°，而外框只有 8°。
- 圆角被拉成椭圆，最小尺寸下肉眼可见。
- 三个按钮宽度不同，于是三个高亮的失真程度也不同，看起来像三套不同的样式。

## 4. 选中指示器测量算法

目标：高亮块精确覆盖当前选中项，并在首次载入时不从左侧滑入。

### 4.1 JS 侧：只负责测量与写变量

```ts
function syncChoiceIndicators(): void {
  for (const group of choiceGroups) {
    const selected = group.querySelector('[data-theme-choice][aria-pressed="true"]');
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
```

要点：

- 用 `getBoundingClientRect()` 而不是 `offsetLeft/offsetWidth`，前者包含小数与缩放，位置更准。
- 减去 `group.clientLeft`，抵消容器左边框，避免整体偏 1px。
- 只写 CSS 变量，不直接改样式属性，位移与过渡都交给 CSS。
- `void group.offsetWidth` 强制一次重排，让初始位置先落地，再加 `is-ready` 打开过渡。

### 4.2 CSS 侧：高亮只是伪元素

```css
.appearance-options {
  position: relative;
  isolation: isolate;
}

.appearance-options::before {
  content: '';
  position: absolute;
  top: 2px;
  bottom: 2px;
  left: 0;
  z-index: 0;
  width: var(--appearance-indicator-width, 0);
  background: var(--ink);
  transform: translateX(var(--appearance-indicator-x, 0));
  transition: transform 0.2s ease, width 0.2s ease;
  pointer-events: none;
}

.appearance-options:not(.is-ready)::before {
  opacity: 0;
  transition: none;
}
```

选项文字层用 `z-index: 1` 压在高亮之上，点击区域不被遮挡；高亮层 `pointer-events: none`，不抢事件。

### 4.3 内缩取值

测量值是选中项的完整宽高，高亮层直接复用即可：

- `width` 取 `--appearance-indicator-width`，`translateX` 取 `--appearance-indicator-x`，不做水平加减。
- 垂直方向用 `top/bottom` 内缩，数值等于容器 `padding`，这样四边间隙一致。
- 不要额外加水平内缩去"补偿斜边"。横向再减 2px、位移再 +2px，会让左右间隙大于上下间隙，看起来就是高亮块被挤在中间。

## 5. 排障记录：高亮块左右间隙偏大

**现象**：上下间隙正常，左右明显更大；选中第一个按钮时，"前面"的空隙尤其突出。

**错误归因**：先怀疑斜边与竖直边界的间距差，于是降低倾角、加大左右内边距。结果间隙更大，问题反而更明显。

**按顺序检查后的真实原因**：

1. 量四边间隙：上下 `3px`、左右 `8px`。差距有 5px，斜边不可能贡献这么多，可以直接排除形状因素。
2. 查覆盖规则：基础规则是 `padding: 2px`，被 `body#top` 的 `padding: 3px 10px` 覆盖，左右内边距是上下的 3 倍多。
3. 查水平补偿：高亮宽度 `-4px`、位移 `+2px`，在左右两侧又各多出 2px。
4. 最后才看斜边：`5°`、高亮高 `25.2px` 时只贡献 `±1.1px`，不是主因。

**修正**：

- 容器 `padding: 3px`，四边一致，不再单独加宽左右。
- 高亮宽度取 `--appearance-indicator-width`，位移取 `--appearance-indicator-x`，不做水平加减。
- 项间距交给 `gap: 4px`，不与内边距混用。

**验证口径**（以下四项应相等）：

- 首项左间隙 = 容器 `padding`。
- 末项右间隙 = 容器 `padding`。
- 高亮上、下间隙 = `top` / `bottom` 的内缩值。
- 高亮宽度 = 选项宽度。

**结论**：先量数值，再改形状。斜边、曲率、圆角都不会凭空产生 5px 的差距，通常是一个被覆盖的 `padding` 或一次多余的水平补偿。

## 6. 复刻检查清单

- [ ] 母形的 `viewBox` 与实际容器宽高比接近，否则不要用 `contain` 之外的等比遮罩。
- [ ] 没有任何 `mask-size: 100% 100%`。
- [ ] 多个同类控件共用同一组角度和圆角参数，切换时只有位移。
- [ ] 首次渲染不出现滑动动画（`is-ready` 门控）。
- [ ] 高亮层不参与命中测试，文字层在其上方。
- [ ] 四边间隙相等：首项左、末项右、高亮上下的间隙都等于容器 `padding`。
- [ ] 高亮宽度取测量值，没有额外的水平减宽或位移补偿。
- [ ] 缩放到 16px / 30px / 128px 各看一次，确认圆角没有变成椭圆、斜边没有变角度。
- [ ] 形状延展不修改母形本身的曲率，母形仍以 [LOGO_DESIGN.md](LOGO_DESIGN.md) 的 G1 定稿为准。

## 7. 代码位置

- 形状令牌：`web/src/styles/global.css` 第 47–49 行（`--shape-b`、`--shape-c`）
- 标签 8px 标记：`web/src/styles/global.css` 第 1193–1202 行
- 空状态图标：`web/src/styles/global.css` 第 1747–1751 行
- 移动底栏标记：`web/src/styles/mobile.css` 第 125–136 行
- 外观切换与高亮：`web/src/styles/global.css` 第 696–725 行
- 指示器测量：`web/src/lib/theme.ts` 第 70–86 行
