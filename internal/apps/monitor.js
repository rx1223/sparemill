const activity = document.getElementById('activity');
const refresh = document.getElementById('refresh-now');
const message = document.getElementById('monitor-message');
let pending = false;
let previous = '';
async function update() {
  if (pending) return;
  pending = true;
  try {
    const repo = activity.dataset.repo;
    const response = await fetch(repo ? '/activity?repository=' + encodeURIComponent(repo) : '/activity', {cache:'no-store'});
    if (!response.ok) throw new Error('panel');
    const html = await response.text();
    if (html !== previous) {
      // Keep an open device action or workflow step in place across polls.
      const openIds = [...activity.querySelectorAll('details[open][id]')].map(item => item.id);
      const focused = document.activeElement;
      const focusId = activity.contains(focused) && focused.id;
      const summaryParent = activity.contains(focused) && focused.matches('summary') && focused.parentElement.id;
      activity.innerHTML = html;
      for (const id of openIds) {
        const item = document.getElementById(id);
        if (item) item.open = true;
      }
      if (focusId) document.getElementById(focusId)?.focus({preventScroll:true});
      else if (summaryParent) document.getElementById(summaryParent)?.querySelector('summary')?.focus({preventScroll:true});
      previous = html;
    }
    message.textContent = '';
  } catch {
    message.textContent = '面板更新失败，请刷新页面或重新打开 Coordinator。';
  } finally {
    pending = false;
  }
}
refresh.addEventListener('click', (event) => { event.preventDefault(); update(); });
update();
setInterval(() => { if (!document.hidden) update(); }, 12000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) update(); });
