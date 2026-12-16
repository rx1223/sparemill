'use strict';
const zh = document.documentElement.lang.startsWith('zh');
const text = (en, cn) => zh ? cn : en;
const $ = selector => document.querySelector(selector);
const video = $('video');

for (const step of document.querySelectorAll('[data-time]')) {
  step.addEventListener('click', event => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || video.error) return;
    event.preventDefault();
    video.currentTime = Number(step.dataset.time);
    video.play().catch(() => { /* Native controls are still available. */ });
    const box = video.getBoundingClientRect();
    if (box.bottom > innerHeight || box.top < 0) video.scrollIntoView({block: 'center'});
  });
}
video.addEventListener('timeupdate', () => {
  for (const step of document.querySelectorAll('[data-time]')) {
    const start = Number(step.dataset.time);
    const end = Number(step.nextElementSibling.dataset.time || 62);
    step.classList.toggle('active', video.currentTime >= start && video.currentTime < end);
  }
});
const copy = $('#copy');
if (navigator.clipboard) {
  copy.hidden = false;
  let timer;
  copy.addEventListener('click', async () => {
    const target = $('.snippet code');
    try {
      await navigator.clipboard.writeText(target.textContent);
      $('#copy span').textContent = text('Copied', '已复制');
    } catch {
      getSelection().selectAllChildren(target);
      $('#copy span').textContent = text('Selected', '已选中');
    }
    clearTimeout(timer);
    timer = setTimeout(() => $('#copy span').textContent = text('Copy', '复制'), 2200);
  });
}

// Reproduce the two equal hosts in TestSmartSchedulingSimulation. No device
// data is read and no changes are sent to Coordinator from this example.
function draw() {
  const count = Number($('input[name="count"]:checked').value);
  const mode = $('input[name="mode"]:checked').value;
  const small = count === 2;
  const sizes = small ? [mode === 'fixed' ? 2 : 6] : mode === 'flex' ? [2,2,1,1] : [2,2,2];
  const local = sizes.length * 2;
  const cpu = sizes.reduce((sum,n) => sum + n, 0);
  const mem = sizes.reduce((sum,n) => sum + (n > 2 ? 12 : 3), 0);
  $('#local').textContent = local;
  $('#hosted').textContent = count - local;
  $('.hosted').classList.toggle('none', count === local);
  for (const label of document.querySelectorAll('.stat')) label.textContent = cpu + ' vCPU · ' + mem + ' GiB';
  for (const bar of document.querySelectorAll('.bars')) {
    bar.replaceChildren();
    const block = (n, idle) => {
      const item = document.createElement('span');
      item.style.flexGrow = n;
      item.textContent = idle ? text(n+' idle', n+' 核空闲') : n + text(' vCPU', ' 核');
      if (idle) item.className = 'idle';
      bar.append(item);
    };
    sizes.forEach(n => block(n, false));
    if (cpu < 6) block(6 - cpu, true);
  }
  $('#outcome').textContent = small
    ? mode === 'fixed'
      ? text('Each computer runs one 2 vCPU job. Four cores on each device remain unallocated.', '每台电脑运行 1 个双核任务，各有 4 核未分配。')
      : text('Each job gets 6 vCPUs and 12 GiB. More cores help only if the work can run in parallel.', '每个任务分到 6 核和 12 GiB。任务需要能并行执行，更多 CPU 才有助于提速。')
    : local === count
      ? text('All eight fit locally. Lower the minimum only if your jobs can run on one vCPU.', '8 个任务都能在本地运行。仅当任务能用 1 核运行时才建议降低下限。')
      : text('With a 2 vCPU minimum, each computer fits three jobs. The last two go to GitHub Hosted.', '每个任务至少 2 核，每台电脑能接 3 个任务。剩余 2 个转到 GitHub 托管。');
}
$('.controls').addEventListener('change', draw);
window.addEventListener('pageshow', draw);
$('#lang').addEventListener('click', event => { event.currentTarget.hash = location.hash; });
draw();
