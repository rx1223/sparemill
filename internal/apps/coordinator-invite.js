(() => {
  function enableCopy(buttonID, fieldID, resultID, success) {
    const button = document.getElementById(buttonID);
    if (!button) return;
    const field = document.getElementById(fieldID);
    const result = document.getElementById(resultID);
    button.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(field.value ?? field.textContent);
        result.textContent = success;
      } catch {
        if (field.select) {
          field.focus();
          field.select();
        } else {
          const range = document.createRange();
          range.selectNodeContents(field);
          const selection = window.getSelection();
          selection.removeAllRanges();
          selection.addRange(range);
        }
        result.textContent = '内容已选中，请按系统复制快捷键。';
      }
    });
  }
  enableCopy('copy-invitation', 'pairing-invitation', 'copy-result', '邀请已复制。');
  for (const button of document.querySelectorAll('[data-copy-invite]')) {
    const id = button.dataset.copyInvite;
    enableCopy(button.id, 'invitation-' + id, 'result-' + id, '邀请已复制。');
  }
  enableCopy('copy-workflow', 'workflow-yaml', 'copy-workflow-result', '工作流 YAML 已复制。');

  const rows = document.getElementById('invite-rows');
  if (rows) {
    let previous = '';
    let fetching = false;
    async function updateInvites() {
      if (document.hidden || fetching || !rows.querySelector('[data-state="pending"]')) return;
      fetching = true;
      try {
        const response = await fetch('/invite/status', {cache: 'no-store'});
        if (!response.ok) return;
        const html = await response.text();
        if (html === previous) return;
        // Wait to replace a row until the administrator finishes interacting with it.
        if (rows.contains(document.activeElement)) return;
        rows.innerHTML = html;
        previous = html;
        const pending = new Set([...rows.querySelectorAll('[data-state="pending"]')].map(row => row.dataset.inviteId));
        for (const result of document.querySelectorAll('[data-invitation-result]')) {
          if (!pending.has(result.dataset.invitationResult)) result.remove();
        }
      } catch {
        // The manual refresh link remains available while disconnected.
      } finally {
        fetching = false;
      }
    }
    setInterval(updateInvites, 12000);
    document.addEventListener('visibilitychange', updateInvites);
  }
  const address = document.getElementById('device-address');
  if (!address) return;
  const check = document.getElementById('check-address');
  const detect = document.getElementById('detect-address');
  const setup = document.getElementById('setup-serve');
  const approval = document.getElementById('serve-approval');
  const status = document.getElementById('address-status');
  const labels = status.dataset;
  address.addEventListener('input', () => {
    status.textContent = '';
    approval.hidden = true;
  });
  async function request(action, fields) {
    const controls = [check, detect, setup, ...address.form.querySelectorAll('button[name=mode]')];
    for (const button of controls) button.disabled = true;
    address.readOnly = true;
    approval.hidden = true;
    status.textContent = labels.progress;
    try {
      const options = {cache: 'no-store', redirect: 'error'};
      if (fields) {
        options.method = 'POST';
        options.body = new URLSearchParams(fields);
      }
      const res = await fetch('/invite/' + action, options);
      const result = await res.json();
      if (!res.ok) {
        status.textContent = result.error || labels.error;
      } else if (result.state === 'approval') {
        status.textContent = '';
        approval.hidden = false;
      } else if (result.address) {
        address.value = result.address;
        status.textContent = result.check_error ? result.check_error + ' ' + labels.retry :
          (result.verified === 'true' ? labels.ok : labels.found);
      } else {
        status.textContent = labels.empty;
      }
    } catch {
      status.textContent = labels.error;
    } finally {
      for (const button of controls) button.disabled = false;
      address.readOnly = false;
    }
  }
  check.addEventListener('click', () => {
    if (address.reportValidity()) request('check', {address: address.value});
  });
  detect.addEventListener('click', () => request('address'));
  setup.addEventListener('click', () => {
    if (window.confirm(setup.dataset.confirm)) request('setup', {confirmed: 'true'});
  });
})();
