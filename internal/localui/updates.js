(async function refreshWhileChecking() {
  const status = document.getElementById('update-status');
  if (!status || status.dataset.busy !== 'true') return;
  try {
    const response = await fetch('/updates/status', {cache: 'no-store'});
    if (response.ok) {
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      const next = doc.getElementById('update-status');
      if (next) status.replaceWith(next);
    }
  } catch {
    // Keep the last visible state while this local app is unavailable.
  }
  setTimeout(refreshWhileChecking, 2000);
})();
