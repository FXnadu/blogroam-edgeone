# 导航按钮设计语言：曲率 × 形状

> 主导航按钮（文章 / 博客目录 / 标签 / 关注 / 提交博客）的不规则轮廓规范。
> 母形体系见 `../blogroam-brand-design/LOGO_DESIGN.md`，形状延展算法见
> `../blogroam-brand-design/SHAPE_SCALING.md`，本文只讲导航按钮的组合规则。

## 1. 核心原则：不规则感来自两个维度的叠加

单靠「四角圆角不同」或单靠「盒子形状不同」，不规则感都不够。
把两者组合起来，每个按钮的轮廓才真正有差异：

```
不规则感 = 四角曲率波动  ×  盒子形状变换
```

- **曲率**：四个角的 `border-radius` 各不相同，形成连续波动，而非「三角同大 + 一角骤收」。
- **形状**：盒子本身可以是矩形、平行四边形、梯形、倒梯形、反向平行四边形。
- 两者按位置轮换组合，5 个按钮得到 5 种不同轮廓。

## 2. 曲率系统

### 2.1 为什么不用「三角同大 + 一角骤收」

母形 A（收角方形）的规范是 `12u / 12u / 10.5u`——三个角同大、一个角略收。
直接套到按钮上，视觉效果更像「磕掉一角的方块」，而非自然磨损的卵石：
骤收角会在三个等角的衬托下变成一个「凹点」，破坏顺滑感。

卵石的曲率是沿轮廓**连续渐变**的，不会出现三个角完全一样、唯独一个角明显小一圈。

### 2.2 波动组 `[14, 11, 8, 12]`

四个角全部不同，沿顺时针形成一次波峰（14）到波谷（8）再回升的波动：

| 顺序 | 左上 | 右上 | 右下 | 左下 |
|---|---|---|---|---|
| 半径 | 14px | 11px | 8px | 12px |

- 相邻角差 2–4px，肉眼可辨但不突兀。
- 振幅 6px（8–14），均值 11.25px，整体软度与母形 A 接近。
- 波谷 8 沿顺时针轮换落点，让每个按钮的「最收角」位置不同。

### 2.3 曲率轮换（4 态）

| 按钮位置 | 左上 | 右上 | 右下 | 左下 | 波谷位置 |
|---|---|---|---|---|---|
| 4n+1 | 14 | 11 | 8 | 12 | 右下 |
| 4n+2 | 12 | 14 | 11 | 8 | 左下 |
| 4n+3 | 8 | 12 | 14 | 11 | 左上 |
| 4n+4 | 11 | 8 | 12 | 14 | 右上 |

后三组是第一组的循环右移，保证每个按钮的曲率节奏一致、只是波谷落点不同。

## 3. 形状系统

5 种盒子形状，用 CSS `transform` 实现：

| 形状 | transform | 说明 |
|---|---|---|
| 矩形 | （无） | 基准 |
| 平行四边形 | `skewX(4deg)` | 向右倾斜 |
| 梯形 | `perspective(200px) rotateX(16deg)` | 上窄下宽 |
| 倒梯形 | `perspective(200px) rotateX(-16deg)` | 上宽下窄 |
| 反向平行四边形 | `skewX(-4deg)` | 向左倾斜 |

梯形/倒梯形用透视 `rotateX` 实现，圆角会随透视产生轻微压缩，
与曲率波动叠加后更接近自然形态。若效果过强，调大 `perspective`
或减小角度；若不够明显，反之。

## 4. 组合规则

曲率按 `4n+x` 轮换（4 态），形状按 `5n+x` 轮换（5 态），
两者独立，5 个按钮得到 5 种不同的曲率+形状组合：

| 按钮 | 曲率组 | 盒子形状 |
|---|---|---|
| 文章（1） | `14 11 8 12` | 矩形 |
| 博客目录（2） | `12 14 11 8` | 平行四边形 `skewX(4°)` |
| 标签（3） | `8 12 14 11` | 梯形 `rotateX(16°)` |
| 关注（4） | `11 8 12 14` | 倒梯形 `rotateX(-16°)` |
| 提交博客（5） | `14 11 8 12` | 反向平行四边形 `skewX(-4°)` |

## 5. 实现技巧：背景形状交给 `::before`

盒子形状变换（`skewX` / `rotateX`）如果直接作用在 `.nav-link` 上，
文字会跟着倾斜或透视变形。正确做法是把背景形状交给 `::before` 伪元素：

```css
.nav-link {
  position: relative;
  isolation: isolate;          /* 创建层叠上下文 */
  display: inline-block;
  padding: 6px 13px;
  color: var(--ink-soft);
  font-size: 14px;
  transition: color 0.18s ease;
}

.nav-link::before {
  content: '';
  position: absolute;
  inset: 0;
  z-index: -1;                 /* 背景在文字之下 */
  border-radius: 14px 11px 8px 12px;   /* 曲率 */
  background: transparent;
  transition: background 0.18s ease;
  transform: ...;              /* 形状变换写在这里 */
}

/* hover / active 只改 ::before 的背景色 */
.nav-link:hover::before { background: var(--paper-2); }
.nav-link.is-active::before { background: var(--ink); }
```

要点：
- 文字层（`.nav-link` 本身）不做任何 `transform`，始终水平。
- `isolation: isolate` + `z-index: -1` 确保背景在文字之下，且不会穿出到 header 背景之后。
- hover 和 is-active 的背景色全部迁移到 `::before`，文字颜色留在 `.nav-link`。

## 6. 间距微差

按钮间距也做轻微不规则，避免机械等距：

```css
.nav-links li { margin-right: 3px; }
.nav-links li:nth-child(2) { margin-right: 1px; }
.nav-links li:nth-child(3) { margin-right: 4px; }
.nav-links li:nth-child(4) { margin-right: 2px; }
.nav-links li:last-child { margin-right: 0; }
```

间距序列 `3 / 1 / 4 / 2 px`，差值在 1–3px，配合形状差异形成节奏。

## 7. 代码位置

- 样式：`web/src/styles/global.css` `.nav-link` 区块
- 结构：`web/src/components/Nav.astro`

## 8. 调参指南

| 想要的效果 | 调整方向 |
|---|---|
| 曲率差异更明显 | 加大振幅（如 `[15, 11, 7, 12]`） |
| 曲率差异更克制 | 缩小振幅（如 `[13, 12, 10, 11]`） |
| 梯形感更强 | `perspective` 调小（如 150px）或角度加大（如 20°） |
| 平行四边形倾斜更明显 | `skewX` 角度加大（如 6°） |
| 整体更软 | 加大均值（如整体 +2px） |
| 整体更硬朗 | 减小均值（如整体 -2px） |

调参时保持「四角全不同、相邻差 ≥ 2px、均值约 11px」三条底线。
