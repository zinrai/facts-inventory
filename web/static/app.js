// Sorting, filtering and copying for the tables of every page. The pages
// read fine without it: it only rearranges what the server sent.
(function () {
  function cellValue(row, i) {
    const cell = row.cells[i];
    if (!cell) return "";
    return cell.dataset.value || cell.textContent.trim();
  }

  function sortBy(table, th, i) {
    const ascending = th.getAttribute("aria-sort") !== "ascending";
    table.querySelectorAll("th[aria-sort]").forEach(function (other) {
      other.removeAttribute("aria-sort");
    });
    th.setAttribute("aria-sort", ascending ? "ascending" : "descending");
    const numeric = th.dataset.sort === "num";
    const body = table.tBodies[0];
    const rows = Array.from(body.rows);
    rows.sort(function (a, b) {
      const x = cellValue(a, i);
      const y = cellValue(b, i);
      const order = numeric ? Number(x) - Number(y) : x.localeCompare(y, undefined, { numeric: true });
      return ascending ? order : -order;
    });
    const fragment = document.createDocumentFragment();
    rows.forEach(function (row) { fragment.appendChild(row); });
    body.appendChild(fragment);
  }

  document.querySelectorAll("table.sortable").forEach(function (table) {
    Array.from(table.tHead.rows[0].cells).forEach(function (th, i) {
      if (!th.dataset.sort) return;
      th.tabIndex = 0;
      th.addEventListener("click", function () { sortBy(table, th, i); });
      th.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          sortBy(table, th, i);
        }
      });
    });
  });

  document.querySelectorAll(".list-filter").forEach(function (input) {
    const list = input.closest(".list");
    const rows = list.querySelector("table").tBodies[0].rows;
    const count = list.querySelector(".count");
    input.addEventListener("input", function () {
      const needle = input.value.trim().toLowerCase();
      let shown = 0;
      Array.from(rows).forEach(function (row) {
        const match = row.textContent.toLowerCase().includes(needle);
        row.hidden = !match;
        if (match) shown++;
      });
      count.textContent = shown;
    });
  });

  // execCommand, not only navigator.clipboard: the clipboard API exists
  // only over HTTPS, and the inventory may be served over plain HTTP.
  document.querySelectorAll("button[data-copy]").forEach(function (button) {
    const source = document.getElementById(button.dataset.copy);
    const label = button.textContent;
    button.addEventListener("click", function () {
      source.select();
      const done = function () {
        button.textContent = "Copied";
        setTimeout(function () { button.textContent = label; }, 1500);
      };
      if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(source.value).then(done);
        return;
      }
      if (document.execCommand("copy")) done();
    });
  });
})();
