(async function refreshUpdateStatus() {
  const status = document.getElementById('update-status');
  if (!status) return;
  const active = status.dataset.busy === 'true' || status.dataset.staged === 'true' || status.dataset.limited === 'true';
  if (!active && status.dataset.scheduled !== 'true') return;
  try {
    const response = await fetch('/updates/status', {cache: 'no-store'});
    if (response.ok) {
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      const next = doc.getElementById('update-status');
      if (next && !status.isEqualNode(next)) {
        const focused = status.contains(document.activeElement);
        status.replaceWith(next);
        if (focused) next.querySelector('button')?.focus({preventScroll: true});
      }
    }
  } catch {
    // Keep the last visible state while this local app is unavailable.
  }
  // This refresh only reads the local app. It never triggers an upstream check.
  setTimeout(refreshUpdateStatus, active ? 2000 : 15000);
})();
