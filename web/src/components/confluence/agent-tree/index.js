"use client";
// Reconstructed from the public affectUI demo bundle for agent-tree.
/* Copied from github.com/cavaldos/confluenceUI @ f039dd2, src/catalog/code/components/agent-tree/index.tsx
 * (index.css beside it is byte-for-byte). Upstream ships this file as a de-minified JavaScript bundle under a
 * .tsx name with type checking switched off; here it is kept as the JavaScript it is (index.js, that first
 * directive line dropped), and index.d.ts declares the surface Wolong uses, so no file opts out of the checker.
 * Wolong patch (7 hunks, each marked "Wolong:"): a node can name its own status (`statusWord`, in place of
 * Queued / Running / Needs you / Done / Failed / Stopped) and its own meter text (`meter`, in place of a summed
 * dollar cost, which would print $0.00 for a seat whose cost nobody reported), and `bar={false}` leaves out the
 * header bar, whose agent count, dollar total and approve / reject popups do not describe a seat roster.
 * Nothing else is changed. */
import * as React from "react";
import * as JSXRuntime from "react/jsx-runtime";
import "./index.css";

var gv = {
    queued: `Queued`,
    running: `Running`,
    waiting: `Needs you`,
    done: `Done`,
    failed: `Failed`,
    stopped: `Stopped`,
  },
  _v = (e) =>
    e > 0 && e < 0.005
      ? `<$0.01`
      : `$${e < 10 ? e.toFixed(2) : Math.round(e).toLocaleString(`en-US`)}`,
  vv = new Intl.NumberFormat(`en-US`),
  yv = (e) => {
    let t = Math.max(0, Math.round(e / 1e3));
    if (t < 60) return `${t}s`;
    let n = Math.floor(t / 60);
    if (n < 60) return `${n}m ${String(t % 60).padStart(2, `0`)}s`;
    let r = Math.floor(n / 60);
    return r < 24
      ? `${r}h ${String(n % 60).padStart(2, `0`)}m`
      : `${Math.floor(r / 24)}d ${r % 24}h`;
  },
  bv = (e) =>
    e
      .split(/\s+/)
      .map((e) => Array.from(e.replace(/^[^\p{L}\p{N}]+/u, ``))[0])
      .filter(Boolean)
      .slice(0, 2)
      .join(``)
      .toUpperCase(),
  xv = (e) => [e, ...(e.children ?? []).flatMap(xv)],
  Sv = (e) => (e.cost ?? 0) + (e.children ?? []).reduce((e, t) => e + Sv(t), 0),
  Cv = () =>
    typeof window < `u` &&
    window.matchMedia(`(prefers-reduced-motion: reduce)`).matches,
  wv = (e, t) => {
    let n = 0,
      r = 0,
      i = e;
    for (; i && i !== t; )
      ((n += i.offsetLeft), (r += i.offsetTop), (i = i.offsetParent));
    return { x: n, y: r, w: e.offsetWidth, h: e.offsetHeight };
  },
  Tv = () =>
    (0, JSXRuntime.jsxs)(`svg`, {
      width: `14`,
      height: `14`,
      viewBox: `0 0 14 14`,
      "aria-hidden": `true`,
      children: [
        (0, JSXRuntime.jsx)(`path`, {
          d: `M7 1.2c.4 2.9 1.9 4.4 4.8 4.8-2.9.4-4.4 1.9-4.8 4.8C6.6 7.9 5.1 6.4 2.2 6 5.1 5.6 6.6 4.1 7 1.2Z`,
          fill: `currentColor`,
        }),
        (0, JSXRuntime.jsx)(`circle`, {
          cx: `11.6`,
          cy: `11.4`,
          r: `1.1`,
          fill: `currentColor`,
          opacity: `0.55`,
        }),
      ],
    }),
  Ev = ({ status: e }) =>
    e === `running`
      ? (0, JSXRuntime.jsxs)(`svg`, {
          className: `ui-agtc__spin`,
          width: `12`,
          height: `12`,
          viewBox: `0 0 24 24`,
          fill: `none`,
          "aria-hidden": `true`,
          children: [
            (0, JSXRuntime.jsx)(`circle`, {
              cx: `12`,
              cy: `12`,
              r: `8.5`,
              stroke: `currentColor`,
              strokeOpacity: `0.25`,
              strokeWidth: `2.5`,
            }),
            (0, JSXRuntime.jsx)(`path`, {
              d: `M12 3.5A8.5 8.5 0 0 1 20.5 12`,
              stroke: `currentColor`,
              strokeLinecap: `round`,
              strokeWidth: `2.5`,
            }),
          ],
        })
      : e === `done`
        ? (0, JSXRuntime.jsx)(`svg`, {
            width: `12`,
            height: `12`,
            viewBox: `0 0 24 24`,
            fill: `none`,
            "aria-hidden": `true`,
            children: (0, JSXRuntime.jsx)(`path`, {
              d: `M5 14L8.5 17.5L19 6.5`,
              stroke: `currentColor`,
              strokeLinecap: `round`,
              strokeLinejoin: `round`,
              strokeWidth: `2.4`,
            }),
          })
        : e === `failed`
          ? (0, JSXRuntime.jsxs)(`svg`, {
              width: `12`,
              height: `12`,
              viewBox: `0 0 24 24`,
              fill: `none`,
              "aria-hidden": `true`,
              children: [
                (0, JSXRuntime.jsx)(`path`, {
                  d: `M13.9248 21H10.0752C5.44476 21 3.12955 21 2.27636 19.4939C1.42317 17.9879 2.60736 15.9914 4.97574 11.9985L6.90057 8.75333C9.17559 4.91778 10.3131 3 12 3C13.6869 3 14.8244 4.91777 17.0994 8.75332L19.0243 11.9985C21.3926 15.9914 22.5768 17.9879 21.7236 19.4939C20.8704 21 18.5552 21 13.9248 21Z`,
                  stroke: `currentColor`,
                  strokeLinecap: `round`,
                  strokeLinejoin: `round`,
                  strokeWidth: `2`,
                }),
                (0, JSXRuntime.jsx)(`path`, {
                  d: `M12 9V13`,
                  stroke: `currentColor`,
                  strokeLinecap: `round`,
                  strokeLinejoin: `round`,
                  strokeWidth: `2.2`,
                }),
                (0, JSXRuntime.jsx)(`path`, {
                  d: `M12 16.8V17`,
                  stroke: `currentColor`,
                  strokeLinecap: `round`,
                  strokeLinejoin: `round`,
                  strokeWidth: `2.6`,
                }),
              ],
            })
          : e === `waiting`
            ? (0, JSXRuntime.jsxs)(`svg`, {
                width: `12`,
                height: `12`,
                viewBox: `0 0 24 24`,
                fill: `none`,
                "aria-hidden": `true`,
                children: [
                  (0, JSXRuntime.jsx)(`path`, {
                    d: `M22 12C22 17.5228 17.5228 22 12 22C6.47715 22 2 17.5228 2 12C2 6.47715 6.47715 2 12 2C17.5228 2 22 6.47715 22 12Z`,
                    stroke: `currentColor`,
                    strokeWidth: `2`,
                  }),
                  (0, JSXRuntime.jsx)(`path`, {
                    d: `M12 7.5V12L14.5 14.5`,
                    stroke: `currentColor`,
                    strokeLinecap: `round`,
                    strokeLinejoin: `round`,
                    strokeWidth: `2`,
                  }),
                ],
              })
            : e === `stopped`
              ? (0, JSXRuntime.jsx)(`svg`, {
                  width: `12`,
                  height: `12`,
                  viewBox: `0 0 24 24`,
                  fill: `none`,
                  "aria-hidden": `true`,
                  children: (0, JSXRuntime.jsx)(`rect`, {
                    x: `6`,
                    y: `6`,
                    width: `12`,
                    height: `12`,
                    rx: `2.5`,
                    stroke: `currentColor`,
                    strokeWidth: `2.2`,
                  }),
                })
              : (0, JSXRuntime.jsx)(`svg`, {
                  width: `12`,
                  height: `12`,
                  viewBox: `0 0 24 24`,
                  fill: `none`,
                  "aria-hidden": `true`,
                  children: (0, JSXRuntime.jsx)(`circle`, {
                    cx: `12`,
                    cy: `12`,
                    r: `3.5`,
                    fill: `currentColor`,
                  }),
                }),
  Dv = () =>
    (0, JSXRuntime.jsx)(`svg`, {
      width: `12`,
      height: `12`,
      viewBox: `0 0 24 24`,
      fill: `none`,
      "aria-hidden": `true`,
      children: (0, JSXRuntime.jsx)(`path`, {
        d: `M18 9.00005C18 9.00005 13.5811 15 12 15C10.4188 15 6 9 6 9`,
        stroke: `currentColor`,
        strokeLinecap: `round`,
        strokeLinejoin: `round`,
        strokeWidth: `1.8`,
      }),
    }),
  Ov = 280,
  kv = 420,
  Av = 60,
  jv = `cubic-bezier(0.32, 0.72, 0.24, 1)`,
  Mv = (e) => [e, ...e.kids.flatMap(Mv)],
  Nv = (e) => Math.max(0, ...e.kids.map((e) => Nv(e) + 1)),
  Pv = { subs: new Set(), id: 0 },
  Fv = (e) => {
    let [t, n] = (0, React.useState)(() => Date.now());
    return (
      (0, React.useEffect)(() => {
        if (!e) return;
        let t = () => n(Date.now());
        return (
          t(),
          Pv.subs.add(t),
          (Pv.id ||= window.setInterval(
            () => Pv.subs.forEach((e) => e()),
            1e3,
          )),
          () => {
            (Pv.subs.delete(t),
              Pv.subs.size || (window.clearInterval(Pv.id), (Pv.id = 0)));
          }
        );
      }, [e]),
      t
    );
  },
  Iv = ({ since: e, until: t, now: n }) => {
    let r = Fv(t === void 0 && n === void 0);
    return (0, JSXRuntime.jsx)(JSXRuntime.Fragment, { children: yv((t ?? n ?? r) - e) });
  };
function Lv({
  root: e,
  beside: t,
  top: n,
  collapsed: r,
  defaultCollapsed: i = [],
  onCollapsedChange: a,
  onSelect: o,
  selected: s,
  onResolve: c,
  now: l,
  formatCost: u = _v,
  title: d = `Agents`,
  className: f,
  // Wolong: `bar: false` leaves out the header bar (agent count, dollar total, approve / reject popups).
  bar: wolongBar = true,
}) {
  let p = (0, React.useRef)(null),
    [h, g] = (0, React.useState)(i),
    _ = r ?? h,
    v = (e) => {
      let t = _.includes(e) ? _.filter((t) => t !== e) : [..._, e];
      (g(t), a?.(t));
    },
    [y, b] = (0, React.useState)(null),
    x = (0, React.useRef)(null);
  (0, React.useEffect)(() => {
    if (!y) return;
    let e = (e) => {
      x.current?.contains(e.target) || b(null);
    };
    return (
      document.addEventListener(`pointerdown`, e),
      () => document.removeEventListener(`pointerdown`, e)
    );
  }, [y]);
  let S = [...xv(e), ...(t ? xv(t) : [])],
    C = s && s !== e.id ? S.find((e) => e.id === s) : void 0,
    w = C ? new Set(xv(C).map((e) => e.id)) : null,
    [T, E] = (0, React.useState)(null),
    D = (e) => ({
      agent: e,
      kids: _.includes(e.id) ? [] : (e.children ?? []).map(D),
    }),
    ee = D(e),
    te = new Set(Mv(ee).map((e) => e.agent.id)),
    [O, k] = (0, React.useState)([]),
    A = O.filter((e) => !te.has(e.shown.agent.id)),
    j = (e) => {
      let t = e.kids.map(j);
      return (
        A.filter((t) => t.parent === e.agent.id)
          .sort((e, t) => e.index - t.index)
          .forEach((e) => t.splice(Math.min(e.index, t.length), 0, e.shown)),
        { ...e, kids: t }
      );
    },
    M = j(ee),
    ne = Mv(M),
    re =
      !T ||
      T.w >=
        Math.max(
          560,
          M.kids.reduce(
            (e, t) => e + T.card + T.indent * Math.max(1, Nv(t)),
            0,
          ) +
            Math.max(0, M.kids.length - 1) * 8,
        ),
    ie = (0, React.useRef)(new Map()),
    ae = (0, React.useRef)(!1),
    N = 0;
  for (let e of ne)
    e.leaving !== void 0 ||
      ie.current.has(e.agent.id) ||
      ie.current.set(
        e.agent.id,
        e === M ? 0 : (ae.current ? 160 : 200) + Math.min(N++, 12) * Av,
      );
  let oe = (0, React.useRef)(new Map()),
    [se, ce] = (0, React.useState)([]),
    [le, ue] = (0, React.useState)({ w: 0, h: 0 }),
    de = (0, React.useRef)({ links: ``, w: 0, h: 0 }),
    fe = (0, React.useRef)(new Map()),
    pe = JSON.stringify([
      re,
      _,
      ne.map((e) => [
        e.agent.id,
        e.agent.status,
        e.leaving ?? ``,
        e.kids.map((e) => e.agent.id),
      ]),
      t ? [t.id, t.status] : null,
    ]),
    me = () => {
      let n = p.current;
      if (!n) return;
      let r = n.getBoundingClientRect(),
        i = n.offsetWidth ? r.width / n.offsetWidth : 1,
        a = (e) => {
          let t = e.getBoundingClientRect();
          return {
            x: (t.left - r.left) / i,
            y: (t.top - r.top) / i,
            w: t.width / i,
            h: t.height / i,
          };
        },
        o = [],
        s = n.querySelector(`:scope > .ui-agtc__level`),
        c = s ? a(s).y : null,
        l = t ? oe.current.get(t.id) : void 0,
        u = l ? a(l).y + a(l).h : 0,
        d = (e, t) => {
          let n = oe.current.get(e.agent.id);
          for (let r of e.kids) {
            let i = oe.current.get(r.agent.id);
            if (n && i) {
              let s = a(n),
                l = a(i),
                d = r.agent.status === `queued` || r.agent.status === `stopped`,
                f = {
                  id: `${e.agent.id}>${r.agent.id}`,
                  muted: d,
                  leaving: r.leaving,
                  enter: ie.current.get(r.agent.id) ?? 0,
                };
              if (re && t === 0) {
                let t = s.x + s.w / 2,
                  n = s.y + s.h,
                  i = l.x + l.w / 2,
                  a = l.y,
                  p = Math.max(n, u),
                  m = Math.round(p + ((c ?? a) - p) / 2),
                  h = i - t,
                  g = Math.max(0, Math.min(8, Math.abs(h) / 2, (a - m) / 2)),
                  _ = Math.sign(h),
                  v = Math.max(
                    0,
                    Math.min(8, Math.abs(h) / 2 - g, (m - n) / 2),
                  ),
                  y = d
                    ? `M${t + _ * v} ${m}`
                    : `M${t} ${n}V${m - v}Q${t} ${m} ${t + _ * v} ${m}`,
                  b =
                    Math.abs(h) < 12
                      ? `${d ? `M${t} ${m}` : `M${t} ${n}V${m}`}V${a}`
                      : `${y}H${i - _ * g}Q${i} ${m} ${i} ${m + g}V${a}`;
                o.push({ ...f, d: b, dot: [t, n] });
                let x = `${e.agent.id}>stem`,
                  S = o.find((e) => e.id === x);
                S
                  ? ((S.muted = S.muted && d),
                    (S.leaving =
                      S.leaving === void 0 || r.leaving === void 0
                        ? void 0
                        : Math.max(S.leaving, r.leaving)),
                    (S.enter = Math.min(S.enter, f.enter)))
                  : o.push({
                      id: x,
                      d: `M${t} ${n}V${m}`,
                      dot: [t, n],
                      muted: d,
                      leaving: r.leaving,
                      enter: f.enter,
                    });
              } else {
                let e = s.x + 21,
                  t = s.y + s.h,
                  n = l.x,
                  r = l.y + 20,
                  i = Math.max(0, Math.min(8, (n - e) / 2, (r - t) / 2)),
                  a =
                    n - e < 2
                      ? `M${e} ${t}V${l.y}`
                      : `M${e} ${t}V${r - i}Q${e} ${r} ${e + i} ${r}H${n}`;
                o.push({ ...f, d: a, dot: [e, t] });
              }
            }
            d(r, t + 1);
          }
        };
      d(M, 0);
      let f = oe.current.get(e.id),
        m = t ? oe.current.get(t.id) : void 0;
      if (f && m) {
        let e = a(f),
          n = a(m),
          r = t.status === `queued` || t.status === `stopped`;
        if (n.x > e.x + e.w) {
          let t = Math.round(e.y + Math.min(e.h, n.h) / 2);
          o.push({
            id: `beside`,
            d: `M${e.x + e.w} ${t}H${n.x}`,
            dot: [e.x + e.w, t],
            muted: r,
            enter: 0,
            dashed: !0,
          });
        } else {
          let t = e.x + 21,
            i = e.y + e.h,
            a = n.y + 20,
            s = Math.max(0, Math.min(8, (n.x - t) / 2, (a - i) / 2));
          o.push({
            id: `beside`,
            d: `M${t} ${i}V${a - s}Q${t} ${a} ${t + s} ${a}H${n.x}`,
            dot: [t, i],
            muted: r,
            enter: 0,
            dashed: !0,
          });
        }
      }
      for (let e of [...fe.current.keys()])
        o.some((t) => t.id === e) || fe.current.delete(e);
      let h = JSON.stringify(o);
      h !== de.current.links && ((de.current.links = h), ce(o));
      let g = [...oe.current.values()].map(a),
        _ = Math.ceil(Math.max(n.clientWidth, ...g.map((e) => e.x + e.w))),
        v = Math.ceil(Math.max(n.clientHeight, ...g.map((e) => e.y + e.h)));
      (_ !== de.current.w || v !== de.current.h) &&
        ((de.current.w = _), (de.current.h = v), ue({ w: _, h: v }));
    },
    he = (0, React.useRef)(me);
  he.current = me;
  let ge = (0, React.useRef)(0),
    P = (0, React.useRef)(0),
    F = (e) => {
      if (
        ((ge.current = Math.max(ge.current, performance.now() + e)), P.current)
      )
        return;
      let t = () => {
        (he.current(),
          (P.current =
            performance.now() < ge.current ? requestAnimationFrame(t) : 0));
      };
      P.current = requestAnimationFrame(t);
    };
  (0, React.useEffect)(
    () => () => {
      (cancelAnimationFrame(P.current), (P.current = 0));
    },
    [],
  );
  let _e = (0, React.useRef)(0),
    ve = (0, React.useRef)(new WeakMap()),
    ye = (0, React.useRef)(new Set()),
    be = (0, React.useRef)(null),
    xe = (e) => {
      let t = e.parentElement,
        n = e.offsetHeight,
        r = ve.current.get(e);
      if (
        (ve.current.set(e, n),
        !t || r === void 0 || Math.abs(r - n) < 0.5 || Cv())
      )
        return;
      let i = t.getAnimations(),
        a = i.length ? t.offsetHeight : r;
      i.forEach((e) => e.cancel());
      let o = `inset(-12px -12px 0 -12px)`;
      (t.animate(
        [
          { height: `${a}px`, clipPath: o },
          { height: `${n}px`, clipPath: o },
        ],
        { duration: kv, easing: jv },
      ),
        (_e.current = performance.now() + kv),
        F(460));
    },
    I = (e, t) => {
      e &&
        (ae.current &&
          Se.current.has(t) &&
          !ve.current.has(e) &&
          ve.current.set(e, 0),
        ye.current.add(e),
        typeof ResizeObserver < `u` &&
          ((be.current ??= new ResizeObserver((e) =>
            e.forEach((e) => xe(e.target)),
          )),
          be.current.observe(e)));
    };
  ((0, React.useLayoutEffect)(() => {
    for (let e of ye.current)
      e.isConnected ? xe(e) : (ye.current.delete(e), be.current?.unobserve(e));
  }),
    (0, React.useEffect)(() => () => be.current?.disconnect(), []));
  let Se = (0, React.useRef)(new Map());
  (0, React.useLayoutEffect)(() => {
    let e = p.current;
    if (!e) return;
    let t = !1;
    for (let [n, r] of oe.current) {
      let i = wv(r, e),
        a = Se.current.get(n),
        o = a ? Math.max(Math.abs(a.x - i.x), Math.abs(a.y - i.y)) : 0;
      (a &&
        o > 0.5 &&
        !(performance.now() < _e.current && o < 40) &&
        !Cv() &&
        (r.animate(
          [
            { translate: `${a.x - i.x}px ${a.y - i.y}px` },
            { translate: `0px 0px` },
          ],
          { duration: kv, easing: jv },
        ),
        (t = !0)),
        Se.current.set(n, i));
    }
    for (let e of [...Se.current.keys()])
      oe.current.has(e) || Se.current.delete(e);
    t && F(460);
  });
  let Ce = (0, React.useRef)(null);
  ((0, React.useLayoutEffect)(() => {
    let t = Ce.current;
    ((Ce.current = ee), (ae.current = !0));
    for (let e of [...ie.current.keys()])
      ne.some((t) => t.agent.id === e && t.leaving === void 0) ||
        ie.current.delete(e);
    if (!t || Cv()) return;
    let n = [],
      r = (e) =>
        e.kids.forEach((t, i) => {
          te.has(t.agent.id)
            ? r(t)
            : n.push({ shown: t, parent: e.agent.id, index: i });
        });
    if ((r(t), !n.length)) return;
    let i = n.flatMap((e) => Mv(e.shown)).reverse(),
      a = new Map(i.map((e, t) => [e.agent.id, t * Av])),
      o = (e) => ({
        ...e,
        leaving: a.get(e.agent.id) ?? 0,
        kids: e.kids.map(o),
      }),
      s = n
        .filter((t) => te.has(t.parent) || t.parent === e.id)
        .map((e) => ({ ...e, shown: o(e.shown) })),
      c = new Set(s.map((e) => e.shown.agent.id));
    k((e) => [...e.filter((e) => !c.has(e.shown.agent.id)), ...s]);
    let l = Ov + (i.length - 1) * Av;
    (window.setTimeout(
      () => k((e) => e.filter((e) => !c.has(e.shown.agent.id))),
      l + 30,
    ),
      F(l + kv + 60));
  }),
    (0, React.useLayoutEffect)(() => {
      (me(), F(900 + Math.min(N, 12) * Av));
    }, [pe]),
    (0, React.useLayoutEffect)(() => {
      let e = p.current;
      if (!e) return;
      let t = new ResizeObserver(() => {
        let t = getComputedStyle(e);
        (E({
          w: e.offsetWidth,
          card: parseFloat(t.getPropertyValue(`--ui-agtc-card-w`)) || 216,
          indent: parseFloat(t.getPropertyValue(`--ui-agtc-indent`)) || 32,
        }),
          he.current());
      });
      return (t.observe(e), () => t.disconnect());
    }, []));
  let we = Date.now();
  for (let e of se) fe.current.has(e.id) || fe.current.set(e.id, we);
  let Te = new Set(
      se
        .filter((e) => we - fe.current.get(e.id) < 700 + e.enter)
        .map((e) => e.id),
    ),
    Ee = (e, t) => {
      let n = e.agent,
        r = n.children ?? [],
        i = _.includes(n.id),
        a = r.length ? Sv(n) : (n.cost ?? 0),
        c =
          n.ended ??
          (n.status === `running` || n.status === `waiting`
            ? void 0
            : n.started),
        d = i ? xv(n).length - 1 : 0,
        f = e.leaving !== void 0;
      return (0, JSXRuntime.jsxs)(`div`, {
        className: `ui-agtc__node`,
        "data-status": n.status,
        "data-depth": t,
        "data-leaving": f ? `` : void 0,
        "aria-hidden": f || void 0,
        style: {
          animationDelay: `${f ? e.leaving : (ie.current.get(n.id) ?? 0)}ms`,
        },
        ref: (e) => {
          e ? oe.current.set(n.id, e) : oe.current.delete(n.id);
        },
        onClick: o && !f ? () => o(n) : void 0,
        tabIndex: o && !f ? 0 : void 0,
        onKeyDown: o
          ? (e) => {
              e.target === e.currentTarget &&
                (e.key === `Enter` || e.key === ` `) &&
                (e.preventDefault(), o(n));
            }
          : void 0,
        "data-clickable": o ? `` : void 0,
        "data-kept": w?.has(n.id) ? `` : void 0,
        "aria-current": s === n.id ? `true` : void 0,
        children: [
          (0, JSXRuntime.jsxs)(`div`, {
            className: `ui-agtc__top`,
            children: [
              (0, JSXRuntime.jsx)(`span`, {
                className: `ui-agtc__avatar`,
                "data-logo": n.avatar ? `` : void 0,
                children: n.avatar ?? bv(n.name),
              }),
              (0, JSXRuntime.jsxs)(`span`, {
                className: `ui-agtc__who`,
                children: [
                  (0, JSXRuntime.jsx)(`span`, {
                    className: `ui-agtc__name`,
                    dir: `auto`,
                    title: n.name,
                    children: n.name,
                  }),
                  n.model &&
                    (0, JSXRuntime.jsx)(`span`, {
                      className: `ui-agtc__model`,
                      title: n.model,
                      children: n.model,
                    }),
                ],
              }),
              (0, JSXRuntime.jsxs)(`span`, {
                className: `ui-agtc__status`,
                "data-status": n.status,
                // Wolong: a node may name its own status.
                children: [(0, JSXRuntime.jsx)(Ev, { status: n.status }), n.statusWord ?? gv[n.status]],
              }),
            ],
          }),
          n.task || n.tools?.length
            ? (0, JSXRuntime.jsxs)(`p`, {
                className: `ui-agtc__task`,
                dir: `auto`,
                title: n.task,
                children: [
                  n.tools &&
                    n.tools.length > 0 &&
                    (0, JSXRuntime.jsxs)(`span`, {
                      className: `ui-agtc__tools`,
                      "aria-hidden": `true`,
                      children: [
                        (n.tools.length > 4
                          ? n.tools.slice(0, 3)
                          : n.tools
                        ).map((e, t) =>
                          (0, JSXRuntime.jsx)(
                            `span`,
                            { className: `ui-agtc__tool`, children: e },
                            t,
                          ),
                        ),
                        n.tools.length > 4 &&
                          (0, JSXRuntime.jsxs)(`span`, {
                            className: `ui-agtc__tool ui-agtc__tool--more`,
                            children: [`+`, n.tools.length - 3],
                          }),
                      ],
                    }),
                  n.task,
                ],
              })
            : null,
          n.extra &&
            (0, JSXRuntime.jsx)(`div`, {
              className: `ui-agtc__extra`,
              children: (0, JSXRuntime.jsx)(`div`, {
                className: `ui-agtc__extra-in`,
                ref: (e) => I(e, n.id),
                children: n.extra,
              }),
            }),
          (0, JSXRuntime.jsxs)(`div`, {
            className: `ui-agtc__meta`,
            children: [
              (0, JSXRuntime.jsxs)(`span`, {
                className: `ui-agtc__cost`,
                title: r.length ? `This branch, with its sub-agents` : void 0,
                children: [
                  (0, JSXRuntime.jsx)(`span`, {
                    className: `ui-agtc__amount`,
                    "data-live": xv(n).some((e) => e.status === `running`)
                      ? ``
                      : void 0,
                    // Wolong: a node may supply its own meter text (tokens, or a cost only when one was reported).
                    children: n.meter ?? u(a),
                  }),
                  n.started
                    ? (0, JSXRuntime.jsxs)(`span`, {
                        className: `ui-agtc__time`,
                        children: [
                          ` · `,
                          (0, JSXRuntime.jsx)(Iv, {
                            since: n.started,
                            until: c,
                            now: l,
                          }),
                        ],
                      })
                    : null,
                ],
              }),
              r.length > 0 &&
                (0, JSXRuntime.jsxs)(`button`, {
                  type: `button`,
                  className: `ui-agtc__fold`,
                  "aria-expanded": !i,
                  "aria-label": i
                    ? `Show ${d} sub-agents of ${n.name}`
                    : `Fold the sub-agents of ${n.name}`,
                  tabIndex: f ? -1 : void 0,
                  onClick: (e) => {
                    (e.stopPropagation(), v(n.id));
                  },
                  children: [i ? `+${d}` : r.length, (0, JSXRuntime.jsx)(Dv, {})],
                }),
            ],
          }),
        ],
      });
    },
    De = (e, t) =>
      (0, JSXRuntime.jsxs)(
        `div`,
        {
          className: `ui-agtc__hang`,
          style: t === 1 ? { "--ui-agtc-col": Math.max(1, Nv(e)) } : void 0,
          role: `treeitem`,
          "aria-expanded": e.agent.children?.length
            ? !_.includes(e.agent.id)
            : void 0,
          // Wolong: the node's own status word.
          "aria-label": `${e.agent.name}: ${e.agent.statusWord ?? gv[e.agent.status]}`,
          children: [
            Ee(e, t),
            e.kids.length > 0 &&
              (0, JSXRuntime.jsx)(`div`, {
                className: `ui-agtc__below`,
                role: `group`,
                children: e.kids.map((e) => De(e, t + 1)),
              }),
          ],
        },
        e.agent.id,
      ),
    Oe = (e, t) => Math.max(t, ...e.kids.map((e) => Oe(e, t + 1))),
    ke = Oe(M, 0),
    Ae = Sv(e),
    je = S.filter((e) => e.status === `running`).length,
    Me = S.filter((e) => e.status === `waiting`).length,
    Ne = S.filter((e) => e.status === `failed`).length,
    Pe = y ? S.filter((e) => e.status === y) : [],
    Fe = (e, t) => {
      (c?.(e, t), Pe.length <= 1 && b(null));
    },
    Ie = new Map();
  for (let e of se) {
    let t = e.dot.join(`,`),
      n = Ie.get(t),
      r = e.leaving;
    n
      ? Ie.set(t, {
          at: n.at,
          muted: n.muted && e.muted,
          leaving:
            n.leaving === void 0 || r === void 0
              ? void 0
              : Math.max(n.leaving, r),
        })
      : Ie.set(t, { at: e.dot, muted: e.muted, leaving: r });
  }
  return (0, JSXRuntime.jsxs)(`div`, {
    className: [`ui-agtc`, f].filter(Boolean).join(` `),
    "data-wide": re ? `` : void 0,
    "data-picking": w ? `` : void 0,
    children: [
      // Wolong: the header bar is optional.
      wolongBar && (0, JSXRuntime.jsxs)(`header`, {
        ref: x,
        className: `ui-agtc__bar`,
        children: [
          (0, JSXRuntime.jsx)(`span`, {
            className: `ui-agtc__spark`,
            children: (0, JSXRuntime.jsx)(Tv, {}),
          }),
          (0, JSXRuntime.jsx)(`span`, {
            className: `ui-agtc__title`,
            dir: `auto`,
            title: d,
            children: d,
          }),
          (0, JSXRuntime.jsxs)(`span`, {
            className: `ui-agtc__sum`,
            "aria-live": `polite`,
            children: [
              (0, JSXRuntime.jsx)(`span`, {
                children:
                  S.length === 1 ? `1 agent` : `${vv.format(S.length)} agents`,
              }),
              je > 0 &&
                (0, JSXRuntime.jsxs)(`span`, {
                  className: `ui-agtc__sum-run`,
                  children: [vv.format(je), ` running`],
                }),
              Me > 0 &&
                (0, JSXRuntime.jsxs)(`button`, {
                  type: `button`,
                  className: `ui-agtc__sum-btn`,
                  "data-kind": `waiting`,
                  "aria-expanded": y === `waiting`,
                  "aria-haspopup": `dialog`,
                  onClick: () => b((e) => (e === `waiting` ? null : `waiting`)),
                  children: [vv.format(Me), ` needs you`, (0, JSXRuntime.jsx)(Dv, {})],
                }),
              Ne > 0 &&
                (0, JSXRuntime.jsxs)(`button`, {
                  type: `button`,
                  className: `ui-agtc__sum-btn`,
                  "data-kind": `failed`,
                  "aria-expanded": y === `failed`,
                  "aria-haspopup": `dialog`,
                  onClick: () => b((e) => (e === `failed` ? null : `failed`)),
                  children: [vv.format(Ne), ` failed`, (0, JSXRuntime.jsx)(Dv, {})],
                }),
              (0, JSXRuntime.jsx)(`span`, {
                className: `ui-agtc__sum-cost`,
                children: (0, JSXRuntime.jsx)(`span`, {
                  className: `ui-agtc__amount`,
                  "data-live": je > 0 ? `` : void 0,
                  children: u(Ae),
                }),
              }),
            ],
          }),
          y &&
            Pe.length > 0 &&
            (0, JSXRuntime.jsx)(`div`, {
              className: `ui-agtc__pop`,
              role: `dialog`,
              "aria-label":
                y === `waiting` ? `Agents that need you` : `Agents that failed`,
              onKeyDown: (e) => e.key === `Escape` && b(null),
              children: Pe.map((e, t) =>
                (0, JSXRuntime.jsxs)(
                  `div`,
                  {
                    className: `ui-agtc__pop-item`,
                    children: [
                      (0, JSXRuntime.jsxs)(`span`, {
                        className: `ui-agtc__pop-head`,
                        children: [
                          (0, JSXRuntime.jsx)(`span`, {
                            className: `ui-agtc__status`,
                            "data-status": e.status,
                            children: (0, JSXRuntime.jsx)(Ev, { status: e.status }),
                          }),
                          (0, JSXRuntime.jsx)(`span`, {
                            className: `ui-agtc__pop-name`,
                            dir: `auto`,
                            children: e.name,
                          }),
                          (0, JSXRuntime.jsx)(`span`, {
                            className: `ui-agtc__pop-task`,
                            dir: `auto`,
                            children: e.task,
                          }),
                        ],
                      }),
                      (y === `waiting` ? e.ask : e.error) &&
                        (0, JSXRuntime.jsx)(`span`, {
                          className: `ui-agtc__pop-text`,
                          dir: `auto`,
                          children: y === `waiting` ? e.ask : e.error,
                        }),
                      (0, JSXRuntime.jsxs)(`span`, {
                        className: `ui-agtc__pop-actions`,
                        children: [
                          (0, JSXRuntime.jsx)(`button`, {
                            type: `button`,
                            className: `ui-agtc__btn`,
                            onClick: () =>
                              Fe(e, y === `waiting` ? `reject` : `dismiss`),
                            children: y === `waiting` ? `Reject` : `Dismiss`,
                          }),
                          (0, JSXRuntime.jsx)(`button`, {
                            type: `button`,
                            className: `ui-agtc__btn ui-agtc__btn--primary`,
                            autoFocus: t === 0,
                            onClick: () =>
                              Fe(e, y === `waiting` ? `approve` : `retry`),
                            children: y === `waiting` ? `Approve` : `Retry`,
                          }),
                        ],
                      }),
                    ],
                  },
                  e.id,
                ),
              ),
            }),
        ],
      }),
      n && (0, JSXRuntime.jsx)(`div`, { className: `ui-agtc__lead`, children: n }),
      (0, JSXRuntime.jsxs)(`div`, {
        ref: p,
        className: `ui-agtc__tree`,
        role: `tree`,
        "aria-label": d,
        style: { "--ui-agtc-depth": ke },
        children: [
          (0, JSXRuntime.jsx)(`svg`, {
            className: `ui-agtc__links`,
            width: le.w,
            height: le.h,
            "aria-hidden": `true`,
            children: se.map((e) =>
              (0, JSXRuntime.jsx)(
                `g`,
                {
                  "data-dashed": e.dashed ? `` : void 0,
                  "data-muted": e.muted ? `` : void 0,
                  "data-fresh":
                    Te.has(e.id) && e.leaving === void 0 && !Cv() ? `` : void 0,
                  "data-leaving": e.leaving === void 0 ? void 0 : ``,
                  children: (0, JSXRuntime.jsx)(`path`, {
                    d: e.d,
                    pathLength: e.dashed ? void 0 : 1,
                    className: `ui-agtc__link`,
                    style: {
                      animationDelay: `${e.leaving === void 0 ? Math.max(0, e.enter - 160) : e.leaving}ms`,
                    },
                  }),
                },
                e.id,
              ),
            ),
          }),
          (0, JSXRuntime.jsxs)(`div`, {
            className: `ui-agtc__root`,
            "data-beside": t ? `` : void 0,
            role: `treeitem`,
            "aria-expanded": e.children?.length ? !_.includes(e.id) : void 0,
            // Wolong: the node's own status word.
            "aria-label": `${e.name}: ${e.statusWord ?? gv[e.status]}`,
            children: [
              Ee(M, 0),
              t &&
                (0, JSXRuntime.jsx)(`div`, {
                  className: `ui-agtc__beside`,
                  role: `treeitem`,
                  // Wolong: the node's own status word.
                  "aria-label": `${t.name}: ${t.statusWord ?? gv[t.status]}, beside ${e.name}`,
                  children: Ee({ agent: t, kids: [] }, 0),
                }),
            ],
          }),
          M.kids.length > 0 &&
            (0, JSXRuntime.jsx)(`div`, {
              className: `ui-agtc__level`,
              role: `group`,
              children: M.kids.map((e) => De(e, 1)),
            }),
          (0, JSXRuntime.jsx)(`svg`, {
            className: `ui-agtc__links ui-agtc__dots`,
            width: le.w,
            height: le.h,
            "aria-hidden": `true`,
            children: [...Ie].map(([e, t]) =>
              (0, JSXRuntime.jsx)(
                `circle`,
                {
                  cx: t.at[0],
                  cy: t.at[1],
                  r: 3.25,
                  className: `ui-agtc__dot`,
                  "data-muted": t.muted ? `` : void 0,
                  "data-leaving": t.leaving === void 0 ? void 0 : ``,
                  style:
                    t.leaving === void 0
                      ? void 0
                      : { animationDelay: `${t.leaving}ms` },
                },
                e,
              ),
            ),
          }),
        ],
      }),
    ],
  });
}
var Rv = "";

export const AgentTree = Lv;
export default AgentTree;
