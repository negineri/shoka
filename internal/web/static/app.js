document.addEventListener("click", async (e) => {
  const btn = e.target.closest("button.copy");
  if (!btn) return;
  try {
    await navigator.clipboard.writeText(btn.dataset.copy);
    const label = btn.textContent;
    btn.textContent = "コピーしました";
    setTimeout(() => { btn.textContent = label; }, 1500);
  } catch (_) {
    // クリップボードが使えない環境では何もしない
  }
});

document.addEventListener("submit", (e) => {
  const form = e.target.closest("form.confirm");
  if (form && !window.confirm(form.dataset.confirm)) e.preventDefault();
});
