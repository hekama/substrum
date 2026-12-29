import { LitElement, html, css } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { Html5Qrcode } from "html5-qrcode";
import { faIcon, faIconHtml } from "./icons";

@customElement("sub-barcode-scanner")
export class SubBarcodeScanner extends LitElement {
  @property({ type: String }) label = "Streckkod / EAN";
  @property({ type: String }) value = "";
  @property({ type: String }) placeholder = "Skanna eller skriv kod...";
  @property({ type: String }) expected = "";
  @property({ type: Boolean }) allowOverride = false;
  @property({ type: Boolean }) disabled = false;

  @state() private scanning = false;
  @state() private scanError = "";

  private scanner: Html5Qrcode | null = null;
  private overlayEl: HTMLDivElement | null = null;

  static styles = css`
    :host {
      display: block;
      font-family: system-ui, -apple-system, sans-serif;
    }

    .label-row {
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
    }

    .expected-chip {
      font-size: 0.72rem;
      font-weight: 700;
      padding: 2px 8px;
      border-radius: 999px;
      background: var(--sub-chip-bg, #e2e8f0);
      color: var(--text-primary, #334155);
      font-family: ui-monospace, monospace;
    }

    .input-row {
      display: flex;
      gap: 8px;
      align-items: stretch;
    }

    input {
      flex: 1;
      min-width: 0;
      padding: 12px 14px;
      border-radius: 10px;
      border: 2px solid var(--border-color, #cbd5e1);
      font-size: 1rem;
      font-weight: 600;
      font-family: ui-monospace, monospace;
      background: var(--sub-input-bg, #fff);
      color: var(--sub-input-text, #0f172a);
      box-sizing: border-box;
    }

    input::placeholder {
      color: var(--sub-muted, #64748b);
    }

    input:focus {
      outline: none;
      border-color: var(--brand-primary, #2563eb);
      box-shadow: 0 0 0 3px rgba(37, 99, 235, 0.2);
    }

    input.valid {
      border-color: var(--sub-valid-border, #16a34a);
      background: var(--sub-valid-bg, #f0fdf4);
    }

    input.invalid {
      border-color: var(--sub-invalid-border, #dc2626);
      background: var(--sub-invalid-bg, #fef2f2);
    }

    .scan-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: 6px;
      padding: 0 16px;
      min-height: 48px;
      border-radius: 10px;
      border: none;
      background: var(--sub-btn-bg, #0f172a);
      color: var(--sub-btn-text, #fff);
      font-size: 0.92rem;
      font-weight: 700;
      cursor: pointer;
      white-space: nowrap;
      flex-shrink: 0;
    }

    .scan-btn:active {
      transform: scale(0.98);
    }

    .scan-btn:disabled {
      opacity: 0.55;
      cursor: not-allowed;
    }

    .status-row {
      margin-top: 6px;
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      font-size: 0.8rem;
      font-weight: 600;
    }

    .hint-msg {
      color: var(--sub-muted, #64748b);
    }

    .warn-msg {
      color: var(--sub-warn-text, #b45309);
    }

    .ok-msg {
      color: var(--sub-ok-text, #15803d);
    }

    .err-msg {
      color: var(--sub-err-text, #b91c1c);
    }

    .override-btn {
      background: var(--sub-warn-bg, #fef3c7);
      color: var(--sub-warn-text, #92400e);
      border: 1px solid var(--sub-warn-border, #fcd34d);
      border-radius: 8px;
      padding: 6px 10px;
      font-size: 0.78rem;
      font-weight: 700;
      cursor: pointer;
    }
  `;

  disconnectedCallback() {
    super.disconnectedCallback();
    void this.stopScanner();
  }

  public get isValid(): boolean {
    const expected = this.expected.trim();
    if (!expected) return true;
    const v = this.value.trim();
    if (!v) return false;
    if (v === expected) return true;
    if (this.allowOverride && v === "0000") return true;
    return false;
  }

  private emitChange(nextVal: string, source: "input" | "scan" = "input") {
    this.value = nextVal;
    this.dispatchEvent(
      new CustomEvent("value-change", {
        detail: { value: nextVal, valid: this.isValid, source },
        bubbles: true,
        composed: true,
      })
    );
  }

  private async startScanner() {
    if (this.disabled || this.scanning) return;
    this.scanError = "";
    this.scanning = true;

    const readerId = `sub-qr-reader-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;

    // Montera i document.body eftersom Html5Qrcode använder document.getElementById
    const overlay = document.createElement("div");
    overlay.style.cssText = [
      "position:fixed",
      "inset:0",
      "z-index:99999",
      "background:#020617",
      "display:flex",
      "flex-direction:column",
      "color:#fff",
      "font-family:system-ui,-apple-system,sans-serif",
      "padding:env(safe-area-inset-top) 0 env(safe-area-inset-bottom)",
    ].join(";");

    const header = document.createElement("div");
    header.style.cssText =
      "display:flex;align-items:center;justify-content:space-between;padding:14px 16px;background:#0f172a;border-bottom:1px solid #1e293b;";
    const headerInfo = document.createElement("div");
    const titleRow = document.createElement("div");
    titleRow.style.cssText =
      "font-weight:800;font-size:1rem;display:flex;align-items:center;gap:8px;";
    titleRow.innerHTML = faIconHtml("barcode");
    const labelSpan = document.createElement("span");
    labelSpan.textContent = this.label;
    titleRow.appendChild(labelSpan);

    const subRow = document.createElement("div");
    subRow.style.cssText = "font-size:0.8rem;color:#94a3b8;margin-top:2px;";
    if (this.expected) {
      subRow.append("Förväntad kod: ");
      const strong = document.createElement("strong");
      strong.style.cssText = "color:#facc15;font-family:monospace;";
      strong.textContent = this.expected;
      subRow.appendChild(strong);
    } else {
      subRow.textContent = "Rikta kameran mot streckkoden";
    }
    headerInfo.append(titleRow, subRow);
    header.appendChild(headerInfo);

    const closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.innerHTML = `${faIconHtml("xmark")} Stäng`;
    closeBtn.style.cssText =
      "background:#dc2626;color:#fff;border:none;border-radius:10px;padding:10px 16px;font-weight:700;font-size:0.95rem;cursor:pointer;display:inline-flex;align-items:center;gap:6px;";
    closeBtn.onclick = () => void this.stopScanner();
    header.appendChild(closeBtn);

    const body = document.createElement("div");
    body.style.cssText =
      "flex:1;display:flex;flex-direction:column;align-items:center;justify-content:center;padding:16px;overflow:hidden;";

    const readerBox = document.createElement("div");
    readerBox.id = readerId;
    readerBox.style.cssText =
      "width:100%;max-width:440px;border-radius:14px;overflow:hidden;background:#000;";
    body.appendChild(readerBox);

    const hint = document.createElement("div");
    hint.textContent = "Håll telefonen 10–20 cm från burkens streckkod";
    hint.style.cssText = "margin-top:14px;font-size:0.85rem;color:#cbd5e1;text-align:center;";
    body.appendChild(hint);

    overlay.appendChild(header);
    overlay.appendChild(body);
    document.body.appendChild(overlay);
    this.overlayEl = overlay;

    try {
      const { Html5Qrcode: QrClass, Html5QrcodeSupportedFormats: Fmt } = await import("html5-qrcode");
      const qr = new QrClass(readerId, {
        formatsToSupport: [
          Fmt.EAN_13,
          Fmt.EAN_8,
          Fmt.CODE_128,
          Fmt.CODE_39,
          Fmt.UPC_A,
          Fmt.UPC_E,
          Fmt.QR_CODE,
          Fmt.DATA_MATRIX,
        ],
        verbose: false,
      });
      this.scanner = qr;

      await qr.start(
        { facingMode: "environment" },
        {
          fps: 12,
          qrbox: { width: 280, height: 140 },
          aspectRatio: 1.333,
        },
        (decodedText) => {
          const clean = decodedText.trim();
          if (typeof navigator !== "undefined" && "vibrate" in navigator) {
            try {
              navigator.vibrate(80);
            } catch {
              // ignore
            }
          }
          this.emitChange(clean, "scan");
          void this.stopScanner();
        },
        () => {
          // Ignorera enstaka olästa bildrutor
        }
      );
    } catch (err: unknown) {
      console.error("Kameraskanning misslyckades:", err);
      const e = err as { message?: string; name?: string };
      this.scanError =
        e?.message?.includes("Permission") || e?.name === "NotAllowedError"
          ? "Kamerabehörighet nekad. Tillåt kamera i webbläsaren eller skriv in koden manuellt."
          : "Kunde inte starta kameran på denna enhet. Skriv in koden manuellt.";
      await this.stopScanner();
    }
  }

  private async stopScanner() {
    const qr = this.scanner;
    this.scanner = null;
    if (qr) {
      try {
        if (qr.isScanning) {
          await qr.stop();
        }
        qr.clear();
      } catch {
        // ignore cleanup error
      }
    }
    if (this.overlayEl) {
      this.overlayEl.remove();
      this.overlayEl = null;
    }
    this.scanning = false;
  }

  render() {
    const hasExpected = Boolean(this.expected.trim());
    const hasValue = Boolean(this.value.trim());
    const valid = this.isValid;
    const inputClass = hasExpected && hasValue ? (valid ? "valid" : "invalid") : "";

    return html`
      <div class="label-row">
        <label>${this.label}</label>
        ${hasExpected
          ? html`<span class="expected-chip">Ska vara: ${this.expected}</span>`
          : ""}
      </div>

      <div class="input-row">
        <input
          type="text"
          inputmode="text"
          class=${inputClass}
          placeholder=${this.placeholder}
          ?disabled=${this.disabled}
          .value=${this.value}
          @input=${(e: Event) => this.emitChange((e.target as HTMLInputElement).value, "input")}
        />
        <button
          type="button"
          class="scan-btn"
          ?disabled=${this.disabled || this.scanning}
          @click=${this.startScanner}
        >
          ${faIcon("barcode")} Skanna
        </button>
      </div>

      ${this.scanError ? html`<div class="status-row err-msg">${faIcon("warning")} ${this.scanError}</div>` : ""}

      ${hasExpected
        ? html`
            <div class="status-row">
              <div>
                ${!hasValue
                  ? html`<span class="hint-msg">Skanna burkens EAN-kod för att verifiera sorten</span>`
                  : this.value.trim() === "0000" && this.allowOverride
                  ? html`<span class="warn-msg">${faIcon("warning")} Override aktiv (0000 – streckkod saknas)</span>`
                  : valid
                  ? html`<span class="ok-msg">${faIcon("circleCheck")} GTIN stämmer!</span>`
                  : html`<span class="err-msg">${faIcon("circleXmark")} GTIN stämmer inte! Ska vara: ${this.expected}</span>`}
              </div>
              ${this.allowOverride && !valid
                ? html`
                    <button
                      type="button"
                      class="override-btn"
                      ?disabled=${this.disabled}
                      @click=${() => this.emitChange("0000", "input")}
                    >
                      0000 (Kod saknas)
                    </button>
                  `
                : ""}
            </div>
          `
        : ""}
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "sub-barcode-scanner": SubBarcodeScanner;
  }
}
