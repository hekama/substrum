import { html, svg, TemplateResult } from "lit";

interface IconDef {
  w: number;
  h: number;
  d: string;
}

const ICONS = {
  signature: {
    w: 24,
    h: 24,
    d: "M2 19h20v2H2v-2zm2.5-3.2c1.2-2.4 2.5-6.8 3.6-6.8 1.2 0 .3 5.2 1.6 5.2 1 0 2.1-2.5 3.1-2.5.9 0 1.2 1.6 2.1 1.6 1.1 0 2.1-1.3 3.1-1.3h2.5v2H18c-.8 0-1.6 1.3-3.1 1.3-1.2 0-1.9-.9-2.3-1.5-.8 1-1.8 2.4-3.1 2.4-1.6 0-2-2.2-1.9-3.9-.6 1.4-1.2 2.9-1.7 4l-1.4-.5z",
  },
  barcode: {
    w: 24,
    h: 24,
    d: "M2 5h2v14H2V5zm3 0h1v14H5V5zm2 0h2v14H7V5zm3 0h1v14h-1V5zm2 0h3v14h-3V5zm4 0h1v14h-1V5zm2 0h1v14h-1V5zm2 0h2v14h-2V5z",
  },
  xmark: {
    w: 24,
    h: 24,
    d: "M18.3 5.7a1 1 0 0 0-1.4 0L12 10.6 7.1 5.7a1 1 0 1 0-1.4 1.4l4.9 4.9-4.9 4.9a1 1 0 1 0 1.4 1.4l4.9-4.9 4.9 4.9a1 1 0 0 0 1.4-1.4L13.4 12l4.9-4.9a1 1 0 0 0 0-1.4z",
  },
  warning: {
    w: 24,
    h: 24,
    d: "M12 2 1 21h22L12 2zm0 4.8L19.5 19h-15L12 6.8zM11 10v5h2v-5h-2zm0 6v2h2v-2h-2z",
  },
  circleCheck: {
    w: 24,
    h: 24,
    d: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm-1.2 14.2-4-4 1.4-1.4 2.6 2.6 5.6-5.6 1.4 1.4-7 7z",
  },
  circleXmark: {
    w: 24,
    h: 24,
    d: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm4.2 12.8-1.4 1.4L12 13.4l-2.8 2.8-1.4-1.4L10.6 12 7.8 9.2l1.4-1.4L12 10.6l2.8-2.8 1.4 1.4L13.4 12l2.8 2.8z",
  },
} as const satisfies Record<string, IconDef>;

export type IconName = keyof typeof ICONS;

export function faIcon(
  name: IconName,
  opts?: { color?: string; size?: string; marginRight?: string }
): TemplateResult {
  const def = ICONS[name];
  const styleParts = [
    "display:inline-block",
    `width:${opts?.size ?? "1em"}`,
    `height:${opts?.size ?? "1em"}`,
    "vertical-align:-0.14em",
    "flex-shrink:0",
  ];
  if (opts?.color) styleParts.push(`color:${opts.color}`);
  if (opts?.marginRight) styleParts.push(`margin-right:${opts.marginRight}`);

  return html`<svg
    aria-hidden="true"
    focusable="false"
    viewBox="0 0 ${def.w} ${def.h}"
    style=${styleParts.join(";")}
  >
    ${svg`<path fill="currentColor" d=${def.d}></path>`}
  </svg>`;
}

export function faIconHtml(name: IconName, color?: string): string {
  const def = ICONS[name];
  const colorStyle = color ? `color:${color};` : "";
  return `<svg aria-hidden="true" focusable="false" viewBox="0 0 ${def.w} ${def.h}" style="display:inline-block;width:1em;height:1em;vertical-align:-0.14em;flex-shrink:0;${colorStyle}"><path fill="currentColor" d="${def.d}"></path></svg>`;
}
