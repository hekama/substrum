// Substrum PWA registration, install prompt & short Wi-Fi drop offline queue.
// Strict scope: only text/SVG operator forms tagged with [data-offline-queue] (never photos/files).
(function () {
  const QUEUE_KEY = 'substrum_offline_queue';
  let deferredInstallPrompt = null;
  let flushing = false;
  let syncNotice = '';
  let syncNoticeTimer = null;

  function generateUUID() {
    if (window.crypto && typeof window.crypto.randomUUID === 'function') {
      return window.crypto.randomUUID();
    }
    return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, function (c) {
      const r = (Math.random() * 16) | 0;
      const v = c === 'x' ? r : (r & 0x3) | 0x8;
      return v.toString(16);
    });
  }

  function loadQueue() {
    try {
      const raw = window.localStorage.getItem(QUEUE_KEY);
      if (!raw) return [];
      const parsed = JSON.parse(raw);
      return Array.isArray(parsed) ? parsed : [];
    } catch (_) {
      return [];
    }
  }

  function saveQueue(items) {
    try {
      if (!items.length) {
        window.localStorage.removeItem(QUEUE_KEY);
      } else {
        window.localStorage.setItem(QUEUE_KEY, JSON.stringify(items));
      }
    } catch (_) {
      // Ignore storage quota errors cleanly.
    }
  }

  function isQueueableForm(form) {
    if (!form || !form.matches || !form.matches('form[data-offline-queue]')) {
      return false;
    }
    // Never queue multipart / photo / file uploads in localStorage.
    const enctype = (form.getAttribute('enctype') || '').toLowerCase();
    if (enctype.includes('multipart/form-data')) {
      return false;
    }
    if (form.querySelector('input[type="file"]')) {
      return false;
    }
    return true;
  }

  function ensureClientId(form) {
    let input = form.querySelector('input[name="client_id"]');
    if (!input) {
      input = document.createElement('input');
      input.type = 'hidden';
      input.name = 'client_id';
      form.appendChild(input);
    }
    if (!input.value) {
      input.value = generateUUID();
    }
    return input.value;
  }

  function showNotice(msg) {
    syncNotice = msg;
    if (syncNoticeTimer) window.clearTimeout(syncNoticeTimer);
    renderBanner();
    syncNoticeTimer = window.setTimeout(function () {
      syncNotice = '';
      renderBanner();
    }, 4000);
  }

  function renderBanner() {
    const banner = document.getElementById('pwa-sync-banner');
    if (!banner) return;

    const textEl = document.getElementById('pwa-sync-text');
    const syncBtn = document.getElementById('pwa-sync-btn');
    const queue = loadQueue();
    const offline = navigator.onLine === false;

    if (!offline && queue.length === 0 && !syncNotice) {
      banner.classList.add('hidden');
      return;
    }

    banner.classList.remove('hidden');
    banner.classList.remove(
      'bg-amber-50',
      'border-amber-200',
      'text-amber-900',
      'dark:bg-amber-950/60',
      'dark:border-amber-800/80',
      'dark:text-amber-200',
      'bg-emerald-50',
      'border-emerald-200',
      'text-emerald-900',
      'dark:bg-emerald-950/60',
      'dark:border-emerald-800/80',
      'dark:text-emerald-200'
    );

    if (!offline && queue.length === 0 && syncNotice) {
      banner.classList.add(
        'bg-emerald-50',
        'border-emerald-200',
        'text-emerald-900',
        'dark:bg-emerald-950/60',
        'dark:border-emerald-800/80',
        'dark:text-emerald-200'
      );
      if (textEl) textEl.textContent = syncNotice;
      if (syncBtn) syncBtn.classList.add('hidden');
      return;
    }

    banner.classList.add(
      'bg-amber-50',
      'border-amber-200',
      'text-amber-900',
      'dark:bg-amber-950/60',
      'dark:border-amber-800/80',
      'dark:text-amber-200'
    );
    if (queue.length > 0) {
      const noun = queue.length === 1 ? 'post väntar' : 'poster väntar';
      const prefix = offline ? 'Offline — ' : '';
      if (textEl) {
        textEl.textContent = flushing
          ? 'Synkroniserar sparade poster...'
          : prefix + queue.length + ' ' + noun + ' på synkronisering.';
      }
      if (syncBtn) {
        if (!offline && !flushing) {
          syncBtn.classList.remove('hidden');
        } else {
          syncBtn.classList.add('hidden');
        }
      }
    } else if (offline) {
      if (textEl) {
        textEl.textContent = 'Ingen nätverksanslutning — nya kontroller och stopp köas lokalt tills Wi-Fi är tillbaka.';
      }
      if (syncBtn) syncBtn.classList.add('hidden');
    }
  }

  function enqueueForm(form) {
    if (!isQueueableForm(form)) return false;

    const url = form.getAttribute('hx-post') || form.getAttribute('action');
    if (!url) return false;

    const clientId = ensureClientId(form);
    const params = new URLSearchParams();
    const fd = new FormData(form);
    for (const [key, value] of fd.entries()) {
      // Strictly ignore any File/Blob values.
      if (typeof value === 'string') {
        params.append(key, value);
      }
    }
    if (!params.get('client_id')) {
      params.set('client_id', clientId);
    }

    const queue = loadQueue();
    if (!queue.some((item) => item.id === clientId)) {
      queue.push({
        id: clientId,
        url: url,
        method: 'POST',
        body: params.toString(),
        label: form.getAttribute('data-offline-label') || 'Formulär',
        queuedAt: new Date().toISOString(),
      });
      saveQueue(queue);
    }

    // Clear form so operator sees it was safely captured.
    form.reset();
    const idInput = form.querySelector('input[name="client_id"]');
    if (idInput) idInput.value = '';
    const sig = form.querySelector('input[name="signature"]');
    if (sig) sig.value = '';
    const pad = form.querySelector('sub-signature-pad');
    if (pad && typeof pad.clear === 'function') pad.clear();
    const errEl = form.querySelector('.form-error-msg');
    if (errEl) errEl.textContent = '';

    const kind = form.getAttribute('data-offline-queue');
    if (kind === 'control') {
      form.dispatchEvent(new CustomEvent('control-saved', { bubbles: true }));
    } else if (kind === 'stop') {
      form.dispatchEvent(new CustomEvent('stop-saved', { bubbles: true }));
    }

    renderBanner();
    return true;
  }

  async function flushQueue() {
    if (flushing || navigator.onLine === false) return;
    const queue = loadQueue();
    if (queue.length === 0) {
      renderBanner();
      return;
    }

    flushing = true;
    renderBanner();

    const remaining = [];
    let syncedCount = 0;
    let authRequired = false;

    for (let i = 0; i < queue.length; i++) {
      const item = queue[i];
      const controller = typeof AbortController === 'function' ? new AbortController() : null;
      const timer = controller ? window.setTimeout(function () { controller.abort(); }, 15000) : null;
      try {
        const resp = await fetch(item.url, {
          method: item.method || 'POST',
          headers: {
            'Content-Type': 'application/x-www-form-urlencoded; charset=UTF-8',
            'X-Offline-Replay': 'true',
          },
          body: item.body,
          credentials: 'same-origin',
          signal: controller ? controller.signal : undefined,
        });
        if (resp.ok) {
          syncedCount++;
        } else if (resp.status === 401 || resp.status === 403 || resp.status === 429) {
          // Session expired / forbidden / rate-limited: never silently discard operator data.
          authRequired = resp.status === 401 || resp.status === 403;
          remaining.push(item);
          for (let j = i + 1; j < queue.length; j++) {
            remaining.push(queue[j]);
          }
          break;
        } else if (resp.status >= 400 && resp.status < 500) {
          // Permanent validation error on queued payload — drop to avoid blocking the queue forever.
          continue;
        } else {
          remaining.push(item);
        }
      } catch (_) {
        // Still offline, timed out, or transient drop — preserve item and everything after it.
        remaining.push(item);
        for (let j = i + 1; j < queue.length; j++) {
          remaining.push(queue[j]);
        }
        break;
      } finally {
        if (timer) window.clearTimeout(timer);
      }
    }

    saveQueue(remaining);
    flushing = false;

    if (authRequired) {
      showNotice('Sessionen har gått ut — logga in igen för att synka sparade poster.');
      return;
    }

    if (syncedCount > 0 && remaining.length === 0) {
      const noun = syncedCount === 1 ? 'köad post synkroniserad.' : 'köade poster synkroniserade.';
      showNotice(syncedCount + ' ' + noun);
      // Reload Batchlogg views cleanly so newly synced controls/stops appear immediately.
      if (window.location.pathname.startsWith('/batches')) {
        window.setTimeout(function () {
          window.location.reload();
        }, 700);
      }
    } else {
      renderBanner();
    }
  }

  // Attach client_id before every HTMX submit on queueable forms.
  document.addEventListener('htmx:configRequest', function (event) {
    const form = event.target && event.target.closest ? event.target.closest('form[data-offline-queue]') : null;
    if (!isQueueableForm(form)) return;
    const clientId = ensureClientId(form);
    if (event.detail && event.detail.parameters) {
      event.detail.parameters['client_id'] = clientId;
    }
  });

  // Reset client_id on successful submit so the next submission gets a fresh UUID.
  document.addEventListener('htmx:afterRequest', function (event) {
    if (!event.detail || !event.detail.successful) return;
    const form = event.target && event.target.closest ? event.target.closest('form[data-offline-queue]') : null;
    if (!form) return;
    const idInput = form.querySelector('input[name="client_id"]');
    if (idInput) idInput.value = '';
  });

  // Queue text/SVG operator form submissions on short Wi-Fi drop (htmx:sendError).
  document.addEventListener('htmx:sendError', function (event) {
    const form = event.target && event.target.closest ? event.target.closest('form[data-offline-queue]') : null;
    if (!isQueueableForm(form)) return;
    enqueueForm(form);
  });

  // PWA Install prompt handling (Chrome/Edge/Android).
  window.addEventListener('beforeinstallprompt', function (event) {
    event.preventDefault();
    deferredInstallPrompt = event;
    document.querySelectorAll('[data-pwa-install-btn]').forEach(function (btn) {
      btn.classList.remove('hidden');
    });
  });

  window.addEventListener('appinstalled', function () {
    deferredInstallPrompt = null;
    document.querySelectorAll('[data-pwa-install-btn]').forEach(function (btn) {
      btn.classList.add('hidden');
    });
  });

  window.SubstrumPWA = {
    flushQueue: flushQueue,
    promptInstall: async function () {
      if (!deferredInstallPrompt) return;
      deferredInstallPrompt.prompt();
      try {
        await deferredInstallPrompt.userChoice;
      } finally {
        deferredInstallPrompt = null;
        document.querySelectorAll('[data-pwa-install-btn]').forEach(function (btn) {
          btn.classList.add('hidden');
        });
      }
    },
  };

  window.addEventListener('online', function () {
    renderBanner();
    flushQueue();
  });
  window.addEventListener('offline', renderBanner);

  document.addEventListener('DOMContentLoaded', function () {
    renderBanner();
    flushQueue();

    if ('serviceWorker' in navigator) {
      navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch(function () {
        // Ignore SW registration error on untrusted HTTP/self-signed contexts cleanly.
      });
    }
  });
})();
