for (const button of document.querySelectorAll('[data-copy-line]')) {
  button.addEventListener('click', async () => {
    const line = button.previousElementSibling;
    const result = button.nextElementSibling;
    try {
      await navigator.clipboard.writeText(line.textContent);
      result.textContent = ' 已复制';
    } catch {
      const selection = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(line);
      selection.removeAllRanges();
      selection.addRange(range);
      result.textContent = ' 已选中，请手动复制';
    }
  });
}
