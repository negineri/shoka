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

(() => {
  const builder = document.querySelector("[data-opds-builder]");
  if (!builder) return;
  const base = builder.dataset.opdsBase;
  const out = builder.querySelector("[data-opds-url]");
  const copyBtn = builder.querySelector("[data-opds-copy]");
  const quality = builder.querySelector('select[name="pseQuality"]');
  const formats = Array.from(builder.querySelectorAll('input[name="pseFormats"]'));
  const update = () => {
    const tokens = [];
    if (quality && quality.value) tokens.push(quality.value);
    tokens.push(...formats.filter((el) => el.checked).map((el) => el.value).sort());
    const url = tokens.length > 0 ? `${base}/pse/${tokens.join("-")}` : base;
    if (out) out.textContent = url;
    if (copyBtn) copyBtn.dataset.copy = url;
  };
  builder.addEventListener("change", update);
  update();
})();

(() => {
  const tbody = document.querySelector("tbody[data-poll-sources]");
  if (!tbody || tbody.dataset.hasScanning !== "1") return;
  const url = tbody.dataset.pollSources;

  const renderScanCell = (cell, item) => {
    cell.textContent = "";
    if (item.scanning) {
      cell.textContent = "スキャン中…";
      return;
    }
    if (!item.lastScanAt) {
      cell.textContent = "未実行";
      return;
    }
    cell.append(document.createTextNode(item.lastScanAt));
    cell.append(document.createElement("br"));
    const span = document.createElement("span");
    span.className = item.lastScanStatus === "error" ? "error-text" : "muted";
    span.textContent = item.lastError ? `${item.lastScanStatus}: ${item.lastError}` : item.lastScanStatus;
    cell.append(span);
  };

  let timer = null;
  const poll = async () => {
    try {
      const res = await fetch(url, { credentials: "same-origin" });
      if (!res.ok) return;
      const items = await res.json();
      let anyScanning = false;
      for (const item of items) {
        if (item.scanning) anyScanning = true;
        const row = tbody.querySelector(`tr[data-source-id="${item.id}"]`);
        if (!row) continue;
        const booksCell = row.querySelector('[data-col="books"]');
        if (booksCell) booksCell.textContent = String(item.bookCount);
        const scanCell = row.querySelector('[data-col="scan"]');
        if (scanCell) renderScanCell(scanCell, item);
        for (const btn of row.querySelectorAll('button[type="submit"]')) {
          btn.disabled = Boolean(item.scanning);
        }
      }
      if (!anyScanning) {
        clearInterval(timer);
        tbody.dataset.hasScanning = "0";
        const flash = document.querySelector(".flash");
        if (flash && (flash.textContent.includes("スキャンを開始しました") || flash.textContent.includes("スキャン中です"))) {
          flash.textContent = "スキャンが完了しました。";
        }
      }
    } catch (_) {
      // 一時的な通信エラーは次のポーリングで再試行する
    }
  };

  timer = setInterval(poll, 2000);
})();
