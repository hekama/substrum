import { LitElement, html, css, PropertyValues } from "lit";
import { customElement, property, query, state } from "lit/decorators.js";
import { faIcon } from "./icons";

interface StrokePoint {
  x: number;
  y: number;
  time: number;
}

const SVG_NS = "http://www.w3.org/2000/svg";

@customElement("sub-signature-pad")
export class SubSignaturePad extends LitElement {
  @property({ type: String }) label = "Signatur";
  @property({ type: String }) value = "";
  @property({ type: Boolean }) disabled = false;
  @property({ type: Number }) height = 160;

  @query("#sig-svg") private svgEl!: SVGSVGElement;
  @query("#paths-group") private pathsGroup!: SVGGElement;

  @state() private hasStroke = false;
  @state() private existingPreviewUrl = "";

  private isDrawing = false;
  private activePointerId: number | null = null;
  private svgWidth = 340;
  private svgHeight = 160;
  private lastPoint: StrokePoint | null = null;
  private lastMidPoint: { x: number; y: number } | null = null;
  private lastWidth = 3.2;
  private lastEmittedValue = "";

  private readonly onResize = () => {
    if (!this.hasStroke) {
      this.syncSvgSize();
    }
  };

  static styles = css`
    :host {
      display: block;
      font-family: system-ui, -apple-system, sans-serif;
    }

    .top-row {
      display: flex;
      justify-content: space-between;
      align-items: center;
      margin-bottom: 6px;
      gap: 8px;
    }

    label {
      font-size: 0.82rem;
      font-weight: 700;
      color: var(--text-primary, #334155);
      display: inline-flex;
      align-items: center;
      gap: 6px;
    }

    .clear-btn {
      background: var(--bg-subtle, #f1f5f9);
      color: var(--text-secondary, #475569);
      border: 1px solid var(--border-color, #cbd5e1);
      border-radius: 8px;
      padding: 4px 10px;
      font-size: 0.78rem;
      font-weight: 700;
      cursor: pointer;
      font-family: inherit;
    }

    .clear-btn:hover {
      border-color: var(--brand-primary, #0284c7);
    }

    .clear-btn:active {
      opacity: 0.85;
    }

    .pad-wrap {
      position: relative;
      border: 2px dashed var(--sub-border-dashed, #94a3b8);
      border-radius: 12px;
      background: var(--sub-surface, #ffffff);
      overflow: hidden;
      touch-action: none;
    }

    .pad-wrap.signed {
      border-style: solid;
      border-color: var(--sub-valid-border, #16a34a);
      background: var(--sub-surface, #ffffff);
    }

    svg.sig-canvas {
      display: block;
      width: 100%;
      cursor: crosshair;
      touch-action: none;
      user-select: none;
      -webkit-user-select: none;
      filter: var(--sub-sig-filter, none);
    }

    .existing-preview {
      position: absolute;
      inset: 0;
      width: 100%;
      height: 100%;
      object-fit: contain;
      pointer-events: none;
      filter: var(--sub-sig-filter, none);
    }

    .placeholder {
      position: absolute;
      inset: 0;
      display: flex;
      align-items: center;
      justify-content: center;
      pointer-events: none;
      color: var(--sub-muted, #94a3b8);
      font-size: 0.88rem;
      font-weight: 600;
    }

    .baseline {
      position: absolute;
      left: 16px;
      right: 16px;
      bottom: 24px;
      height: 1px;
      background: var(--sub-divider, #e2e8f0);
      pointer-events: none;
    }
  `;

  connectedCallback() {
    super.connectedCallback();
    window.addEventListener("resize", this.onResize);
  }

  disconnectedCallback() {
    super.disconnectedCallback();
    window.removeEventListener("resize", this.onResize);
  }

  protected firstUpdated() {
    this.syncSvgSize();
    this.applyExternalValue(this.value);
  }

  protected updated(changed: PropertyValues) {
    if (changed.has("height") && !this.hasStroke) {
      this.syncSvgSize();
    }
    if (changed.has("value") && this.value !== this.lastEmittedValue && !this.isDrawing) {
      this.applyExternalValue(this.value);
    }
  }

  private applyExternalValue(val: string) {
    const trimmed = String(val ?? "").trim();
    if (this.pathsGroup) {
      this.pathsGroup.innerHTML = "";
    }
    if (!trimmed) {
      this.existingPreviewUrl = "";
      this.hasStroke = false;
      this.lastEmittedValue = "";
      return;
    }
    if (trimmed.startsWith("data:image/")) {
      this.existingPreviewUrl = trimmed;
      this.hasStroke = true;
    } else if (trimmed.startsWith("<svg")) {
      this.existingPreviewUrl = `data:image/svg+xml;utf8,${encodeURIComponent(trimmed)}`;
      this.hasStroke = true;
    } else {
      this.existingPreviewUrl = "";
      this.hasStroke = false;
    }
  }

  private syncSvgSize() {
    if (!this.svgEl) return;
    const rect = this.svgEl.getBoundingClientRect();
    this.svgWidth = Math.round(rect.width) || 340;
    this.svgHeight = Math.round(rect.height) || this.height || 160;
    this.svgEl.setAttribute("viewBox", `0 0 ${this.svgWidth} ${this.svgHeight}`);
  }

  private getCoordinates(e: PointerEvent): { x: number; y: number } {
    const rect = this.svgEl.getBoundingClientRect();
    const scaleX = rect.width > 0 ? this.svgWidth / rect.width : 1;
    const scaleY = rect.height > 0 ? this.svgHeight / rect.height : 1;
    return {
      x: (e.clientX - rect.left) * scaleX,
      y: (e.clientY - rect.top) * scaleY,
    };
  }

  private handlePointerDown(e: PointerEvent) {
    if (this.disabled || !this.svgEl || !this.pathsGroup) return;
    if (e.pointerType === "mouse" && e.button !== 0) return;
    e.preventDefault();

    // Om en tidigare sparad signatur visas, börja på en ren yta när användaren ritar om
    if (this.existingPreviewUrl) {
      this.existingPreviewUrl = "";
      this.pathsGroup.innerHTML = "";
    }
    if (this.pathsGroup.childNodes.length === 0) {
      this.syncSvgSize();
    }

    this.isDrawing = true;
    this.activePointerId = e.pointerId;
    try {
      this.svgEl.setPointerCapture(e.pointerId);
    } catch {
      // ignore
    }

    const coords = this.getCoordinates(e);
    const now = performance.now();

    this.lastPoint = { ...coords, time: now };
    this.lastMidPoint = { ...coords };
    this.lastWidth = 3.2;

    // Rita ut initial rund startkontakt
    const circle = document.createElementNS(SVG_NS, "circle");
    circle.setAttribute("cx", coords.x.toFixed(1));
    circle.setAttribute("cy", coords.y.toFixed(1));
    circle.setAttribute("r", (this.lastWidth / 2).toFixed(1));
    circle.setAttribute("fill", "#0f172a");
    this.pathsGroup.appendChild(circle);

    if (!this.hasStroke) {
      this.hasStroke = true;
    }
  }

  private handlePointerMove(e: PointerEvent) {
    if (
      !this.isDrawing ||
      this.disabled ||
      !this.lastPoint ||
      !this.lastMidPoint ||
      (this.activePointerId !== null && e.pointerId !== this.activePointerId)
    ) {
      return;
    }
    e.preventDefault();

    const now = performance.now();
    const currentPoint: StrokePoint = { ...this.getCoordinates(e), time: now };

    const dx = currentPoint.x - this.lastPoint.x;
    const dy = currentPoint.y - this.lastPoint.y;
    const distance = Math.hypot(dx, dy);

    // Ignorera minimala jitter-rörelser
    if (distance < 2) return;

    const timeDelta = Math.max(1, now - this.lastPoint.time);
    const velocity = distance / timeDelta; // px per millisekund

    const maxWidth = 8.0;
    const minWidth = 2.8;

    // 1. Mjukt dämpad målbredd
    const targetWidth = Math.max(minWidth, maxWidth / (1 + velocity * 0.75));

    // 2. Starkare filter (80% historia / 20% ny) för att eliminera ryckiga hopp
    const newWidth = this.lastWidth * 0.8 + targetWidth * 0.2;

    const midPoint = {
      x: (this.lastPoint.x + currentPoint.x) / 2,
      y: (this.lastPoint.y + currentPoint.y) / 2,
    };

    // 3. Dela kurvan i 4 sub-steg och rita varje bit med glidande stroke-width
    const steps = 4;
    let prevX = this.lastMidPoint.x;
    let prevY = this.lastMidPoint.y;

    for (let i = 1; i <= steps; i++) {
      const t = i / steps;

      // Kvadratisk Bézier-formel för punkt på kurvan vid position t
      const subX =
        Math.pow(1 - t, 2) * this.lastMidPoint.x +
        2 * (1 - t) * t * this.lastPoint.x +
        Math.pow(t, 2) * midPoint.x;

      const subY =
        Math.pow(1 - t, 2) * this.lastMidPoint.y +
        2 * (1 - t) * t * this.lastPoint.y +
        Math.pow(t, 2) * midPoint.y;

      const stepWidth = this.lastWidth + (newWidth - this.lastWidth) * t;

      const seg = document.createElementNS(SVG_NS, "line");
      seg.setAttribute("x1", prevX.toFixed(1));
      seg.setAttribute("y1", prevY.toFixed(1));
      seg.setAttribute("x2", subX.toFixed(1));
      seg.setAttribute("y2", subY.toFixed(1));
      seg.setAttribute("stroke", "#0f172a");
      seg.setAttribute("stroke-linecap", "round");
      seg.setAttribute("stroke-width", stepWidth.toFixed(2));

      this.pathsGroup.appendChild(seg);

      prevX = subX;
      prevY = subY;
    }

    this.lastPoint = currentPoint;
    this.lastMidPoint = midPoint;
    this.lastWidth = newWidth;

    if (!this.hasStroke) {
      this.hasStroke = true;
    }
  }

  private handlePointerUp(e: PointerEvent) {
    if (!this.isDrawing) return;
    if (this.activePointerId !== null && e.pointerId !== this.activePointerId) return;
    this.isDrawing = false;
    this.activePointerId = null;

    try {
      this.svgEl.releasePointerCapture(e.pointerId);
    } catch {
      // ignore
    }

    if (this.lastMidPoint && this.lastPoint && this.pathsGroup) {
      const seg = document.createElementNS(SVG_NS, "path");
      seg.setAttribute("fill", "none");
      seg.setAttribute("stroke", "#0f172a");
      seg.setAttribute("stroke-linecap", "round");
      seg.setAttribute("stroke-linejoin", "round");
      seg.setAttribute("stroke-width", this.lastWidth.toFixed(2));
      seg.setAttribute(
        "d",
        `M ${this.lastMidPoint.x.toFixed(1)} ${this.lastMidPoint.y.toFixed(1)} L ${this.lastPoint.x.toFixed(1)} ${this.lastPoint.y.toFixed(1)}`
      );
      this.pathsGroup.appendChild(seg);
    }

    this.emitSignature();
  }

  private buildSvgExport(): { dataUrl: string; rawSvg: string } | null {
    if (!this.pathsGroup || this.pathsGroup.childNodes.length === 0) return null;
    const rawSvg = `<svg xmlns="${SVG_NS}" viewBox="0 0 ${this.svgWidth} ${this.svgHeight}" width="${this.svgWidth}" height="${this.svgHeight}">${this.pathsGroup.innerHTML}</svg>`;
    const dataUrl = `data:image/svg+xml;utf8,${encodeURIComponent(rawSvg)}`;
    return { dataUrl, rawSvg };
  }

  private emitSignature() {
    const exported = this.buildSvgExport();
    if (!exported) return;
    this.lastEmittedValue = exported.dataUrl;
    this.value = exported.dataUrl;
    this.dispatchEvent(
      new CustomEvent("signature-change", {
        detail: {
          dataUrl: exported.dataUrl,
          rawSvg: exported.rawSvg,
        },
        bubbles: true,
        composed: true,
      })
    );
  }

  public save() {
    const exported = this.buildSvgExport();
    if (!exported) return;
    this.lastEmittedValue = exported.dataUrl;
    this.value = exported.dataUrl;
    this.dispatchEvent(
      new CustomEvent("signature-saved", {
        detail: {
          image: exported.dataUrl,
          rawSvg: exported.rawSvg,
          category: "signatures",
        },
        bubbles: true,
        composed: true,
      })
    );
  }

  public clear() {
    if (this.pathsGroup) {
      this.pathsGroup.innerHTML = "";
    }
    this.existingPreviewUrl = "";
    this.hasStroke = false;
    this.lastPoint = null;
    this.lastMidPoint = null;
    this.lastEmittedValue = "";
    this.value = "";
    this.dispatchEvent(
      new CustomEvent("signature-change", {
        detail: { dataUrl: "", rawSvg: "" },
        bubbles: true,
        composed: true,
      })
    );
    this.dispatchEvent(new CustomEvent("signature-cleared", { bubbles: true, composed: true }));
  }

  render() {
    return html`
      <div class="top-row">
        <label>${faIcon("signature")} ${this.label}</label>
        ${this.hasStroke && !this.disabled
          ? html`<button type="button" class="clear-btn" @click=${this.clear}>Rensa</button>`
          : ""}
      </div>
      <div class="pad-wrap ${this.hasStroke ? "signed" : ""}">
        <svg
          id="sig-svg"
          class="sig-canvas"
          style="height:${this.height}px;"
          @pointerdown=${this.handlePointerDown}
          @pointermove=${this.handlePointerMove}
          @pointerup=${this.handlePointerUp}
          @pointercancel=${this.handlePointerUp}
        >
          <g id="paths-group"></g>
        </svg>
        ${this.existingPreviewUrl
          ? html`<img class="existing-preview" src=${this.existingPreviewUrl} alt="Sparad signatur" />`
          : ""}
        <div class="baseline"></div>
        ${!this.hasStroke
          ? html`<div class="placeholder">Skriv din signatur här med fingret</div>`
          : ""}
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "sub-signature-pad": SubSignaturePad;
  }
}
