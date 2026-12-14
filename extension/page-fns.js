// sark page functions: the only JavaScript sark runs inside a page.
// This file is shared byte for byte by the extension (extension/page-fns.js)
// and the server browser (internal/browser/page-fns.js); a Go test checks
// that the two copies match. Each entry is a function source in a template
// string with no backticks inside. None of them reads cookies, storage or the
// value of a password field.
self.SARK_PAGE_FNS = {
  readyState: `function () { return document.readyState; }`,

  pageInfo: `function () { return { url: location.href, title: document.title, ready: document.readyState }; }`,

  hasText: `function (t) { return !!document.body && document.body.innerText.indexOf(t) !== -1; }`,

  isPassword: `function () { return this instanceof HTMLInputElement && this.type === 'password'; }`,

  selectAll: `function () {
    if (typeof this.focus === 'function') this.focus();
    if (typeof this.select === 'function') { this.select(); return true; }
    if (this.isContentEditable) {
      const r = document.createRange(); r.selectNodeContents(this);
      const s = getSelection(); s.removeAllRanges(); s.addRange(r); return true;
    }
    return false;
  }`,

  setValue: `function (v) {
    if (!('value' in this)) return false;
    if (this.value === v) return true;
    const proto = this instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const d = Object.getOwnPropertyDescriptor(proto, 'value');
    if (d && d.set) d.set.call(this, v); else this.value = v;
    this.dispatchEvent(new Event('input', { bubbles: true }));
    this.dispatchEvent(new Event('change', { bubbles: true }));
    return this.value === v;
  }`,

  selectOptions: `function (values) {
    if (!(this instanceof HTMLSelectElement)) return { error: 'not a <select> element' };
    const want = values.map(function (v) { return String(v).trim(); });
    const picked = [];
    for (const o of this.options) {
      const hit = want.indexOf(o.value) !== -1 || want.indexOf(o.label.trim()) !== -1 || want.indexOf(o.text.trim()) !== -1;
      if (this.multiple) o.selected = hit;
      else if (hit && picked.length === 0) { this.value = o.value; }
      if (hit) picked.push(o.label.trim() || o.value);
    }
    if (picked.length === 0) {
      return { error: 'no option matches ' + JSON.stringify(values) + '; options are ' + JSON.stringify(Array.from(this.options).map(function (o) { return o.label.trim() || o.value; }).slice(0, 50)) };
    }
    this.dispatchEvent(new Event('input', { bubbles: true }));
    this.dispatchEvent(new Event('change', { bubbles: true }));
    return { selected: this.multiple ? picked : picked.slice(0, 1) };
  }`,

  scrollBy: `function (y) { window.scrollBy(0, y); return window.scrollY; }`
};
