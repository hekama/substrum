import { LitElement, html } from "lit";
import { customElement, property, state } from "lit/decorators.js";

const MAX_DIMENSION = 1400;
const JPEG_QUALITY = 0.82;

interface ExtractResponse {
  value?: string | null;
  confidence?: string;
  notes?: string;
  product_name?: string | null;
  match_status?: string;
  match_note?: string;
  image_id?: number;
  error?: string;
}

type MatchStatus = "" | "match" | "mismatch" | "uncertain";

const boolAttrConverter = {
  fromAttribute(val: string | null): boolean {
    if (val === null) return false;
    const norm = val.trim().toLowerCase();
    return norm === "" || norm === "true" || norm === "1" || norm === "yes";
  },
};

/**
 * Reusable Light-DOM Lit Web Component that pairs a standard form text input
 * with a mobile camera -> Gemini Vision extraction button and optional
 * server-side traceability photo archiving.
 *
 * Light DOM (`createRenderRoot() { return this; }`) ensures the rendered
 * `<input>` participates natively in standard `<form>` and HTMX submissions.
 */
@customElement("ui-gemini-input")
export class UiGeminiInput extends LitElement {
  @property({ type: String }) name = "";
  @property({ type: String }) value = "";
  @property({ type: String }) placeholder = "";
  @property({ type: String, attribute: "extract-type" }) extractType = "";
  @property({ converter: boolAttrConverter, attribute: "save-image" }) saveImage = false;
  @property({ type: String, attribute: "batch-id" }) batchId = "";
  @property({ type: String, attribute: "compare-expected" }) compareExpected = "";
  @property({ type: String }) endpoint = "/api/extract";
  @property({ converter: boolAttrConverter }) required = false;

  @state() private loading = false;
  @state() private errorMsg = "";
  @state() private statusMsg = "";
  @state() private imageId = "";
  @state() private productName = "";
  @state() private matchStatus: MatchStatus = "";
  @state() private matchNote = "";

  // Render into Light DOM so <input> participates natively in <form> & HTMX
  protected override createRenderRoot() {
    return this;
  }

  private get textInputEl(): HTMLInputElement | null {
    return this.querySelector<HTMLInputElement>('input[data-gemini-text]');
  }

  private get fileInputEl(): HTMLInputElement | null {
    return this.querySelector<HTMLInputElement>('input[data-gemini-file]');
  }

  private onTextInput(e: Event) {
    const target = e.target as HTMLInputElement;
    this.value = target.value;
    if (this.errorMsg) {
      this.errorMsg = "";
    }
  }

  private triggerCamera() {
    if (this.loading) return;
    const input = this.fileInputEl;
    if (!input) return;
    input.value = "";
    input.click();
  }

  private async compressImage(file: File): Promise<Blob> {
    let source: ImageBitmap | HTMLImageElement;
    let srcWidth: number;
    let srcHeight: number;
    let revokeUrl: string | null = null;

    if (typeof createImageBitmap === "function") {
      try {
        const bitmap = await createImageBitmap(file);
        source = bitmap;
        srcWidth = bitmap.width;
        srcHeight = bitmap.height;
      } catch {
        const loaded = await this.loadViaImgElement(file);
        source = loaded.img;
        srcWidth = loaded.width;
        srcHeight = loaded.height;
        revokeUrl = loaded.url;
      }
    } else {
      const loaded = await this.loadViaImgElement(file);
      source = loaded.img;
      srcWidth = loaded.width;
      srcHeight = loaded.height;
      revokeUrl = loaded.url;
    }

    try {
      const maxDim = Math.max(srcWidth, srcHeight);
      const scale = maxDim > MAX_DIMENSION ? MAX_DIMENSION / maxDim : 1;
      if (scale === 1 && file.type === "image/jpeg" && file.size <= 600 * 1024) {
        return file;
      }
      const targetW = Math.max(1, Math.round(srcWidth * scale));
      const targetH = Math.max(1, Math.round(srcHeight * scale));

      const canvas = document.createElement("canvas");
      canvas.width = targetW;
      canvas.height = targetH;
      const ctx = canvas.getContext("2d");
      if (!ctx) {
        canvas.width = 0;
        canvas.height = 0;
        return file;
      }
      ctx.drawImage(source, 0, 0, targetW, targetH);

      const blob = await new Promise<Blob | null>((resolve) =>
        canvas.toBlob((b) => resolve(b), "image/jpeg", JPEG_QUALITY)
      );
      canvas.width = 0;
      canvas.height = 0;
      return blob ?? file;
    } finally {
      if ("close" in source && typeof source.close === "function") {
        source.close();
      }
      if (revokeUrl) {
        URL.revokeObjectURL(revokeUrl);
      }
    }
  }

  private loadViaImgElement(
    file: File
  ): Promise<{ img: HTMLImageElement; width: number; height: number; url: string }> {
    return new Promise((resolve, reject) => {
      const url = URL.createObjectURL(file);
      const img = new Image();
      img.onload = () => {
        resolve({
          img,
          width: img.naturalWidth || img.width,
          height: img.naturalHeight || img.height,
          url,
        });
      };
      img.onerror = () => {
        URL.revokeObjectURL(url);
        reject(new Error("Kunde inte läsa vald bild."));
      };
      img.src = url;
    });
  }

  private async onFileSelected(e: Event) {
    const fileInput = e.target as HTMLInputElement;
    const file = fileInput.files && fileInput.files[0];
    if (!file) return;

    if (!this.extractType.trim()) {
      this.errorMsg = "Saknar extract-type på fältet.";
      return;
    }

    this.loading = true;
    this.errorMsg = "";
    this.statusMsg = "";
    this.productName = "";
    this.matchStatus = "";
    this.matchNote = "";

    try {
      const compressed = await this.compressImage(file);
      const fd = new FormData();
      fd.append("photo", compressed, "capture.jpg");
      fd.append("extract_type", this.extractType.trim());
      if (this.saveImage) {
        fd.append("save_image", "true");
      }
      if (this.batchId.trim()) {
        fd.append("batch_id", this.batchId.trim());
      }
      if (this.compareExpected.trim()) {
        fd.append("compare_expected", this.compareExpected.trim());
      }

      const url = this.endpoint.trim() || "/api/extract";
      const controller = typeof AbortController === "function" ? new AbortController() : null;
      const timer = controller ? window.setTimeout(() => controller.abort(), 25000) : null;
      let resp: Response;
      try {
        resp = await fetch(url, {
          method: "POST",
          body: fd,
          credentials: "same-origin",
          signal: controller ? controller.signal : undefined,
        });
      } finally {
        if (timer !== null) window.clearTimeout(timer);
      }

      let data: ExtractResponse = {};
      try {
        data = (await resp.json()) as ExtractResponse;
      } catch {
        // Non-JSON error body handled below
      }

      if (!resp.ok) {
        this.errorMsg =
          data.error ||
          (resp.status === 503
            ? "Gemini API är inte konfigurerad."
            : "Kunde inte läsa av bilden. Försök igen eller skriv in manuellt.");
        return;
      }

      if (typeof data.image_id === "number" && data.image_id > 0) {
        this.imageId = String(data.image_id);
      }
      if (typeof data.product_name === "string" && data.product_name.trim()) {
        this.productName = data.product_name.trim();
      }
      const rawStatus = typeof data.match_status === "string" ? data.match_status.trim().toLowerCase() : "";
      if (rawStatus === "match" || rawStatus === "mismatch" || rawStatus === "uncertain") {
        this.matchStatus = rawStatus;
      }
      if (typeof data.match_note === "string" && data.match_note.trim()) {
        this.matchNote = data.match_note.trim();
      }

      const extracted = typeof data.value === "string" ? data.value.trim() : "";
      if (!extracted) {
        this.errorMsg =
          (data.notes && data.notes.trim()) ||
          "Ingen kod kunde läsas av från bilden. Skriv in manuellt eller ta en ny bild.";
        return;
      }

      this.value = extracted;
      await this.updateComplete;
      const inputEl = this.textInputEl;
      if (inputEl) {
        inputEl.value = extracted;
        inputEl.dispatchEvent(new Event("input", { bubbles: true }));
        inputEl.dispatchEvent(new Event("change", { bubbles: true }));
      }

      const parts: string[] = [];
      if (data.confidence === "low") {
        parts.push("Osäker avläsning — kontrollera koden");
      }
      if (data.notes && data.notes.trim()) {
        parts.push(data.notes.trim());
      }
      if (this.imageId) {
        parts.push(`Foto arkiverat (#${this.imageId})`);
      }
      this.statusMsg = parts.join(" · ");
    } catch {
      this.errorMsg = "Nätverksfel vid bildläsning. Skriv in koden manuellt eller försök igen.";
    } finally {
      this.loading = false;
      fileInput.value = "";
    }
  }

  private renderMatchBadge() {
    if (!this.matchStatus) return null;

    const detail = this.matchNote || this.productName;
    if (this.matchStatus === "match") {
      return html`
        <div
          data-match-status="match"
          class="flex items-start gap-1.5 rounded-md border border-emerald-200 dark:border-emerald-800/80 bg-emerald-50 dark:bg-emerald-950/50 px-2 py-1 text-[11px] text-emerald-800 dark:text-emerald-200"
        >
          <span class="inline-flex items-center gap-1 font-bold shrink-0">
            <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <polyline points="20 6 9 17 4 12"></polyline>
            </svg>
            Rätt produkt
          </span>
          ${detail ? html`<span class="min-w-0 break-words">${detail}</span>` : null}
        </div>
      `;
    }

    if (this.matchStatus === "mismatch") {
      return html`
        <div
          role="alert"
          data-match-status="mismatch"
          class="flex items-start gap-1.5 rounded-md border border-red-300 dark:border-red-800 bg-red-50 dark:bg-red-950/60 px-2 py-1 text-[11px] text-red-800 dark:text-red-200"
        >
          <span class="inline-flex items-center gap-1 font-bold shrink-0">
            <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <line x1="18" y1="6" x2="6" y2="18"></line>
              <line x1="6" y1="6" x2="18" y2="18"></line>
            </svg>
            Fel produkt!
          </span>
          ${detail ? html`<span class="min-w-0 break-words">${detail}</span>` : null}
        </div>
      `;
    }

    return html`
      <div
        role="status"
        data-match-status="uncertain"
        class="flex items-start gap-1.5 rounded-md border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/50 px-2 py-1 text-[11px] text-amber-900 dark:text-amber-200"
      >
        <span class="inline-flex items-center gap-1 font-bold shrink-0">
          <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"></path>
            <line x1="12" y1="9" x2="12" y2="13"></line>
            <line x1="12" y1="17" x2="12.01" y2="17"></line>
          </svg>
          Kontrollera produkt
        </span>
        ${detail ? html`<span class="min-w-0 break-words">${detail}</span>` : null}
      </div>
    `;
  }

  protected override render() {
    const hiddenName = this.name ? `${this.name}_image_id` : "";
    return html`
      <div class="w-full space-y-1">
        <div class="flex items-stretch gap-1.5">
          <input
            data-gemini-text
            type="text"
            name=${this.name}
            .value=${this.value}
            placeholder=${this.placeholder}
            ?required=${this.required}
            @input=${this.onTextInput}
            class="flex-1 min-w-0 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-900 dark:text-slate-100 px-3 py-2 text-sm font-mono shadow-sm focus:border-teal-600 dark:focus:border-teal-400 focus:outline-none"
          />
          <button
            type="button"
            ?disabled=${this.loading}
            @click=${this.triggerCamera}
            title="Fota etikett och läs av med Gemini"
            aria-label="Fota etikett och läs av med Gemini"
            class="shrink-0 inline-flex items-center justify-center gap-1.5 min-w-[42px] min-h-[38px] rounded-lg border border-teal-600/30 dark:border-teal-500/40 bg-teal-600 hover:bg-teal-700 active:bg-teal-800 disabled:opacity-60 px-2.5 text-white shadow-sm transition"
          >
            ${this.loading
              ? html`
                  <svg class="w-4 h-4 animate-spin" viewBox="0 0 24 24" fill="none" aria-hidden="true">
                    <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="3"></circle>
                    <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v3a5 5 0 00-5 5H4z"></path>
                  </svg>
                `
              : html`
                  <svg class="w-4 h-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"></path>
                    <circle cx="12" cy="13" r="4"></circle>
                  </svg>
                `}
          </button>
          <input
            data-gemini-file
            type="file"
            accept="image/*"
            capture="environment"
            class="sr-only"
            @change=${this.onFileSelected}
          />
        </div>
        ${hiddenName
          ? html`<input type="hidden" name=${hiddenName} .value=${this.imageId} />`
          : null}
        ${this.renderMatchBadge()}
        ${this.errorMsg
          ? html`<p role="alert" class="text-xs font-medium text-red-600 dark:text-red-400">${this.errorMsg}</p>`
          : null}
        ${!this.errorMsg && this.statusMsg
          ? html`<p class="text-[11px] text-teal-700 dark:text-teal-400">${this.statusMsg}</p>`
          : null}
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "ui-gemini-input": UiGeminiInput;
  }
}
