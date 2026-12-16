const diagnostics = document.getElementById('diagnostics-content');
function revealResourceSettings() {
  if (location.hash === '#runner-resources') document.getElementById('runner-resources').open = true;
}
window.addEventListener('hashchange', revealResourceSettings);
revealResourceSettings();
const result = document.getElementById('diagnostics-copy-result');
document.getElementById('copy-diagnostics').addEventListener('click', async () => {
  try {
    await navigator.clipboard.writeText(diagnostics.textContent);
    result.textContent = '诊断信息已复制。';
  } catch {
    const range = document.createRange();
    range.selectNodeContents(diagnostics);
    diagnostics.focus();
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    result.textContent = '已选中诊断信息，请按系统复制快捷键。';
  }
});

const parallelVMs = document.querySelector('input[name="max_runners"]');
const warmPool = document.querySelector('input[name="warm_pool"]');
if (parallelVMs && warmPool) {
  parallelVMs.addEventListener('input', () => {
    if (!parallelVMs.validity.valid) return;
    warmPool.max = parallelVMs.value;
    if (warmPool.valueAsNumber > parallelVMs.valueAsNumber) warmPool.value = parallelVMs.value;
  });
}

const scheduleDays = document.getElementById('schedule-days');
if (scheduleDays) {
  const hours = document.getElementById('schedule-hours');
  function showHours() {
    hours.hidden = scheduleDays.value === 'off';
    for (const input of hours.querySelectorAll('input')) input.required = !hours.hidden;
  }
  scheduleDays.addEventListener('change', showHours);
  showHours();
}

const pairForms = Array.from(document.querySelectorAll('#team-pair, #team-add'));
for (const pairForm of pairForms) {
  const invite = pairForm.elements.code;
  const address = pairForm.elements.url;
  const preview = document.getElementById(invite.getAttribute('aria-describedby'));
  function previewInvite() {
    preview.textContent = '';
    const parts = invite.value.trim().split(/\s+/);
    if (!parts[0]) return;
    if (parts.length === 1 && /^https?:\/\//i.test(parts[0])) {
      preview.textContent = '还缺配对码。请复制管理员发来的整行邀请。';
      return;
    }
    const target = parts.length === 2 ? parts[0] : address.value.trim();
    if (!target || parts.length > 2) {
      preview.textContent = '请粘贴完整邀请，或在可选设置中填写单独收到的地址。';
      return;
    }
    try {
      const url = new URL(target);
      if (/^https?:\/\//i.test(target) && !url.username && !url.password && url.pathname === '/' && !url.search && !url.hash) {
        preview.textContent = '将连接到 ' + url.host;
      }
    } catch {
      // The server validates the submitted address, including transport rules.
    }
  }
  invite.addEventListener('input', previewInvite);
  address.addEventListener('input', previewInvite);
  // Password fields strip line breaks. Preserve a separator if a chat client
  // put the invitation address and code on separate lines.
  invite.addEventListener('paste', event => {
    const text = event.clipboardData?.getData('text/plain');
    if (!text || !/[\r\n]/.test(text)) return;
    event.preventDefault();
    invite.setRangeText(text.replace(/\s+/g, ' '), invite.selectionStart, invite.selectionEnd, 'end');
    previewInvite();
  });
  const paste = pairForm.querySelector('button[type="button"]');
  if (navigator.clipboard?.readText) {
    paste.hidden = false;
    paste.addEventListener('click', async () => {
      try {
        const text = (await navigator.clipboard.readText()).trim();
        if (text) {
          invite.value = text.replace(/\s+/g, ' ');
          previewInvite();
        } else {
          preview.textContent = '剪贴板为空。请先复制管理员发来的邀请。';
        }
      } catch {
        preview.textContent = '请在邀请框内用系统粘贴快捷键粘贴。';
      }
      invite.focus();
    });
  }
}

// The menu and CLI can change sharing while this page remains open. Refresh
// the whole page only when its controls change and the user has no open edit.
const sharing = document.getElementById('sharing-state');
if (sharing) {
  let pending = false;
  const teams = document.getElementById('team-list');
  const hasDraft = () => document.querySelector('#runner-resources[open], #runner-diagnostics[open], #team-list details[open]') ||
    pairForms.some(pairForm => pairForm.contains(document.activeElement) || pairForm.elements.code.value ||
      pairForm.elements.name.value !== pairForm.elements.name.defaultValue ||
      pairForm.elements.url.value !== pairForm.elements.url.defaultValue);
  function showCheckTimes() {
    for (const stamp of document.querySelectorAll('#team-list time')) {
      stamp.textContent = new Date(stamp.dateTime).toLocaleString(document.documentElement.lang);
    }
  }
  // Advance the last local sample between polls. Never keep timing an old
  // Runner when the panel is disconnected, paused or showing a new session.
  let ticker;
  function refreshActivity(source) {
    clearInterval(ticker);
    const capacity = document.getElementById('resource-capacity');
    if (capacity && !source) capacity.hidden = true;
    const activity = sharing.querySelector('#local-activity');
    const sample = source?.querySelector('#local-activity');
    activity.hidden = !sample;
    sharing.querySelector('#activity-unavailable').hidden = !!sample;
    if (!sample) return;
    if (activity !== sample) activity.replaceChildren(...sample.childNodes);
    const timer = activity.querySelector('[data-elapsed]');
    if (!timer || document.hidden) return;
    const start = performance.now() - Number(timer.dataset.elapsed) * 1000;
    ticker = setInterval(() => {
      const seconds = Math.floor((performance.now() - start) / 1000);
      timer.textContent = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
        .map(part => String(part).padStart(2, '0')).join(':');
    }, 1000);
  }
  showCheckTimes();
  refreshActivity(sharing);
  async function refreshSharing() {
    if (pending || document.hidden) return;
    pending = true;
    try {
      const response = await fetch('/', {cache: 'no-store', signal: AbortSignal.timeout?.(8000)});
      if (!response.ok) return refreshActivity(null);
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      const current = page.getElementById('sharing-state');
      // Keep the live offer separate from unsaved settings in the form below.
      const capacity = document.getElementById('resource-capacity');
      const next = page.getElementById('resource-capacity');
      if (capacity) {
        capacity.hidden = !next;
        if (next) capacity.replaceChildren(...next.childNodes);
      }
      const changedControls = !current || current.dataset.phase !== sharing.dataset.phase ||
        current.dataset.repair !== sharing.dataset.repair || current.dataset.primary !== sharing.dataset.primary;
      // Keep the metrics fresh even when replacing the controls would lose focus or edits.
      if (changedControls || sharing.contains(document.activeElement)) {
        refreshActivity(current);
      } else {
        sharing.replaceChildren(...current.childNodes);
        refreshActivity(sharing);
      }
      if (changedControls) {
        if (!hasDraft()) window.location.replace('/');
        return;
      }
      const refreshed = page.getElementById('team-list');
      if (teams && refreshed && !teams.contains(document.activeElement) && !teams.querySelector('details[open]')) {
        teams.replaceChildren(...refreshed.childNodes);
        showCheckTimes();
      }
      if (!document.getElementById('runner-diagnostics').open) {
        diagnostics.textContent = page.getElementById('diagnostics-content').textContent;
      }
    } catch {
      refreshActivity(null);
    } finally {
      pending = false;
    }
  }
  setInterval(refreshSharing, 6000);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) clearInterval(ticker);
    else refreshSharing();
  });
}
