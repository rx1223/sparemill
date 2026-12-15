(async function refreshUpdateStatus() {
  const status = document.getElementById('update-status');
  if (!status || (status.dataset.busy !== 'true' && status.dataset.staged !== 'true')) return;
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
  setTimeout(refreshUpdateStatus, 2000);
})();
