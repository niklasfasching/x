export class Extractor {
  constructor(debug) {
    this.logs = [];
    this.debug = debug;
    this.punctuationRe = /[.]\s|[,!?;]/g;
    this.weights = {
      textArea: 2,
      textLen: 5,
      pCount: 10,
      bpCount: -5,
      longCount: 5,
      actionTextLen: -5,
      commentTextLen: -5,
      depth: 2,
      tagScore: 2,
    }
  }

  log(...vs) {
    if (vs.length != 1) throw new Error(`bad log call: ${JSON.stringify(vs)}`)
    this.logs.push(vs[0])
  }

  async run(document) {
    if (document.readyState !== "complete") throw new Error("document not ready")
    await Promise.all([...document.querySelectorAll("img")].map(img => this.inlineIMG(img)))
    document.querySelectorAll("svg").forEach(img => this.inlineSVG(img));
    const meta = this.parseMeta(document);
    document.querySelectorAll("style, form, button, iframe[src^='cid:']").forEach(el => el.remove()) // TODO: keep buttons?
    const candidates = this.candidates(document);
    if (this.debug) console.log(candidates.length)
    for (let el of candidates.slice(0,5)) {
      // TODO this.log({tag: el.tagName, id: el.id, class: el.className, scores: el.scores, _: el._})
      if (this.debug) console.log(el, el.scores, el._)
    }

    const best = candidates[0] ?? Object.assign(document.body, {scores: {}});
    return {
      ...meta,
      url: location.href,
      scores: best.scores,
      html: best.outerHTML,
      logs: this.logs,
    };
  }

  candidates(document) {
    this.max = {};
    const windowArea = window.innerHeight * window.innerWidth;
    const actionSelector = "a, button";
    const commentSelector = ":is([id*=comments], [class*=comment], [id^=comment-], li:has(cite)):not(html, body)";
    // calculate visible text metrics (length, area, count of punctuation chars) for all elements
    const textWalker = document.createTreeWalker(document, NodeFilter.SHOW_TEXT);
    while (textWalker.nextNode()) {
      const n = textWalker.currentNode, el = n.parentElement;
      const txt = n.textContent.trim();
      if (!txt || !this.isVisible(el) || el.closest("footer, nav, aside") || this.inListing(el)) continue;
      const style = getComputedStyle(el),
            pCount = txt.match(this.punctuationRe)?.length ?? 0,
            isAction = el.closest(actionSelector),
            isComment = el.closest(commentSelector),
            fontSize = Number(style.fontSize.slice(0, -2)),
            approxCharArea = (fontSize * fontSize),
            area = (approxCharArea * txt.length) / windowArea,
            len = txt.length,
            [textLen, actionTextLen, commentTextLen] = isComment ? [0, 0, len] : isAction ? [0, len, 0] : [len, 0, 0],
            textArea = isAction || isComment ? 0 : area;
      for (let el = n.parentElement; el; el = el.parentElement) {
        this.set(el, {actionTextLen, commentTextLen, textLen, textArea, pCount: isComment ? 0 : pCount});
      }
    }

    // calculate element metrics and collect candidates
    const candidates = [];
    const elWalker = document.createTreeWalker(document, NodeFilter.SHOW_ELEMENT);
    const number = (...vs) => vs.find(v => !isNaN(v)) ?? 0
    while (elWalker.nextNode()) {
      const el = elWalker.currentNode;
      // TODO: find a better place to remove attributes
      if (el.style) el.removeAttribute("style");

      // TODO: wait for images to be loaded / force lazy images to load
      const area = number(el.width * el.height,
                          el.offsetHeight * el.offsetWidth,
                          el.clientHeight * el.clientWidth) / windowArea
      const tagScore = el.closest(commentSelector) ? -1 :
            el.closest("main, article, section") ? 1 :
            el.closest("footer, header, nav, aside") ? -1 : 0;

      const longCount = el._ && el._.pCount > 3 ? 1 : 0;
      const bpCount = el.matches("img, svg, button, [role=button], input, textarea") && area <= 0.05 ? 1 : 0;
      let depth = 0;
      for (let p = el.parentElement; p; p = p.parentElement) {
        this.set(p, {bpCount, longCount})
        depth++;
      }
      this.set(el, {depth, tagScore});
      if (area > 0.2) candidates.push(el);
    }

    for (let el of candidates) el.scores = this.score(el);
    candidates.sort((a, b) => b.scores.total - a.scores.total);
    return candidates;
  }

  set(el, kvs) {
    el._ ??= {}
    for (let k in kvs) {
      if (typeof kvs[k] !== "number") el._[k] = kvs[k];
      else {
        el._[k] = (el._[k] ?? 0) + (isNaN(kvs[k]) ? 0 : kvs[k]);
        this.max[k] = Math.max(this.max[k] ?? 0, el._[k]);
      }
    }
  }

  inListing(el) {
    const article = el.closest("article");
    return !!article && [...article.parentElement.children].filter(s => s !== article && s.tagName === "ARTICLE").length >= 2;
  }

  isVisible(el) {
    if (!("isVisible" in el)) {
      el.isVisible = el.checkVisibility({opacityProperty: true, visibilityProperty: true});
    }
    return el.isVisible;
  }

  score(el) {
    const scores = {};
    for (let k in this.weights) {
      scores[k] = this.max[k] ? (((el._[k] ?? 0) / this.max[k]) * this.weights[k]) : 0;
    }
    scores.total = Object.entries(scores).reduce((sum, [k, v]) => sum + v, 0)
    return scores;
  }

  async inlineIMG(img) {
    if (this.debug) return
    try {
      if (!img.complete) {
        img.loading = "eager";
        await new Promise((onload, onerr) => {img.onload = onload, img.onerror = onerr, setTimeout(onload, 5000)})
        this.log(`awaited! ${img.complete}`)
      }
      if (!img.naturalWidth) return;
      const c = document.createElement("canvas");
      const scale = Math.min(1, 2048 / Math.max(img.naturalWidth, img.naturalHeight));
      c.width = Math.round(img.naturalWidth * scale), c.height = Math.round(img.naturalHeight * scale);
      c.getContext("2d").drawImage(img, 0, 0, c.width, c.height);
      img.setAttribute("height", img.clientHeight);
      img.setAttribute("width", img.clientWidth);
      img.src = c.toDataURL("image/webp", 0.8);
      if (img.closest("picture")) img.closest("picture").replaceWith(img);
    } catch (err) {
      console.error("img", img, err)
    }
  }

  inlineSVG(svg) {
    if (this.debug) return
    const img = new Image();
    const xml = new XMLSerializer().serializeToString(svg);
    img.src = "data:image/svg+xml;charset=utf-8," + encodeURIComponent(xml);
    img.setAttribute("height", svg.clientHeight)
    img.setAttribute("width", svg.clientWidth);
    svg.replaceWith(img);
  }

  parseMeta(document) {
    const kvs = {"html:title": document.title};
    for (let m of [...document.querySelectorAll("meta[name], meta[property]")]) {
      const k = m.getAttribute("property") || m.getAttribute("name");
      if (k === "application/ld+json") {
        try { kvs["ld"] = JSON.parse(m.content) } catch(err) { console.log("ld", err) }
      } else {
        kvs[k] = m.content;
      }
    }
    const lds = [kvs.ld ?? []].flat().flatMap(x => x["@graph"] ?? x),
          ld = k => lds.find(x => x[k])?.[k],
          ref = x => lds.find(n => x?.["@id"] && n["@id"] === x["@id"] && n.name) ?? x,
          decode = s => s && new DOMParser().parseFromString(s, "text/html").body.textContent;
    return {
      kvs,
      title: decode(ld("headline")) || kvs["og:title"] || kvs["title"] || kvs["html:title"],
      author: [ref([ld("author")].flat()[0])?.name].flat()[0] || kvs["author"],
      publishedAt: ld("datePublished") || ld("dateCreated") || kvs["article:published_time"],
      image: kvs["og:image"],
    }
  }
}

export function extract(document, debug) {
  try {
    const e = new Extractor(debug)
    return e.run(document)
  } catch(err) {
    console.log(err)
  }
}
