import { LitElement, html } from "lit";
import { customElement, property, state } from "lit/decorators.js";

const MAX_DIMENSION = 1400;
const JPEG_QUALITY = 0.82;

interface ExtractResponse {
  value?: string | null;
  confidence?: string;
  notes?: string;
  image_id?: number;
  error?: string;
}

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
  @property({ type: String }) endpoint = "/api/extract";
  @property({ converter: boolAttrConverter }) required = false;

  @state() private loading = false;
  @state() private errorMsg = "";
  @state() private statusMsg = "";
  @state() private imageId = "";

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
      const targetW = Math.max(1, Math.round(srcWidth * scale));
      const targetH = Math.max(1, Math.round(srcHeight * scale));

      const canvas = document.createElement("canvas");
      canvas.width = targetW;
      canvas.height = targetH;
      const ctx = canvas.getContext("2d");
      if (!ctx) {
        return file;
      }
      ctx.drawImage(source, 0, 0, targetW, targetH);

      const blob = await new Promise<Blob | null>((resolve) =>
        canvas.toBlob((b) => resolve(b), "image/jpeg", JPEG_QUALITY)
      );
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

      const url = this.endpoint.trim() || "/api/extract";
      const resp = await fetch(url, {
        method: "POST",
        body: fd,
        credentials: "same-origin",
      });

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
