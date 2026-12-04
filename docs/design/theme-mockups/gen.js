const fs=require('fs');const path=require('path');
const hex2=h=>{h=h.replace('#','');if(h.length==3)h=[...h].map(c=>c+c).join('');return[0,2,4].map(i=>parseInt(h.slice(i,i+2),16))};
const toHex=r=>'#'+r.map(v=>Math.round(Math.max(0,Math.min(255,v))).toString(16).padStart(2,'0')).join('');
const lum=h=>{const[r,g,b]=hex2(h).map(v=>{v/=255;return v<=0.03928?v/12.92:Math.pow((v+0.055)/1.055,2.4)});return 0.2126*r+0.7152*g+0.0722*b};
const cr=(a,b)=>{const x=lum(a),y=lum(b);return(Math.max(x,y)+0.05)/(Math.min(x,y)+0.05)};
const mix=(a,b,t)=>toHex(hex2(a).map((v,i)=>v+(hex2(b)[i]-v)*t));
const fixes=[];
// push color c away from bgs toward `toward` until ratio>=min against all bgs
function fix(c,bgs,min,toward,label,theme,mode){const o=c;let t=0;
 const ok=x=>bgs.every(b=>cr(x,b)>=min);let x=c;
 while(!ok(x)&&t<1){t+=0.02;x=mix(c,toward,t)}
 if(x!==o)fixes.push(`${theme} ${mode} ${label}: ${o} -> ${x}`);return x}
const TONES={L:{blue:'#1d4ed8',green:'#15803d',amber:'#946205',purple:'#7e22ce',teal:'#0f766e',pink:'#be185d',gray:'#4b5563',red:'#b3261e',orange:'#c2410c'},
 D:{blue:'#93c5fd',green:'#86efac',amber:'#fcd34d',purple:'#d8b4fe',teal:'#5eead4',pink:'#f9a8d4',gray:'#cbd5e1',red:'#fca5a5',orange:'#fdba74'}};
const F={sys:"system-ui,-apple-system,'Segoe UI',Roboto,sans-serif"};
// themes: name, desc, fonts[head,body,mono], rad[s,m,l], pad, bw (surface border px), shadow, L[], D[], extras
const T=[
['Baseline','Current app palette, system sans, flat',['system-ui','system-ui','ui-monospace'],[8,12,14],7,1,'none',
 ['#ffffff','#f3f4f6','#ffffff','#1f2430','#596273','#848b98','#dfe2e8','#3b5ce0'],['#121212','#23262d','#2b2f38','#e6e6e6','#a7aebb','#7a828f','#3a3f49','#5b7bff','#93a8ff']],
['Paper','Warm cream, serif headings, terracotta',['Source Serif 4','Source Sans 3','Source Code Pro'],[6,10,14],8,1,'0 1px 2px rgba(80,50,20,.15)',
 ['#faf5ea','#f1e9d8','#fffdf7','#2b2118','#6b5a48','#8a7860','#e3d8c1','#b4472a'],['#1c1814','#2a241d','#342d25','#efe6d6','#b5a58e','#85755f','#40372b','#d9764f','#eb9a76']],
['Slate Pro','Cool blue-grey, compact, soft shadows',['Inter','Inter','JetBrains Mono'],[5,7,9],5,0,'0 1px 3px rgba(15,25,50,.22)',
 ['#f5f7fa','#e9edf3','#ffffff','#172033','#52607a','#7b88a1','#d6dce7','#2563eb'],['#0f1623','#182133','#1f2a40','#e5eaf3','#9aa8c2','#6c7a96','#2a364d','#3b82f6','#7db0ff']],
['Terminal','Monospace, black and phosphor green',['JetBrains Mono','JetBrains Mono','JetBrains Mono'],[0,0,0],6,1,'none',
 ['#f4f7f2','#e4ece0','#ffffff','#0e1a0e','#3f5a3f','#5d7a5d','#c9d6c4','#15692a'],['#050805','#0d140d','#131c13','#c8f5c8','#7fb37f','#3f7a3f','#1b2b1b','#22c55e','#4ade80']],
['High Contrast','Pure black and white, thick edges',['Atkinson Hyperlegible','Atkinson Hyperlegible','Atkinson Hyperlegible'],[4,6,8],9,2,'none',
 ['#ffffff','#f0f0f0','#ffffff','#000000','#2e2e2e','#000000','#767676','#0000cc'],['#000000','#141414','#1c1c1c','#ffffff','#e0e0e0','#ffffff','#8c8c8c','#ffd400','#ffd400']],
['Pastel Mint','Muted mint pastels, round and friendly',['Nunito','Nunito','Fira Mono'],[12,18,22],9,0,'0 2px 8px rgba(30,90,70,.14)',
 ['#f2faf6','#e1f3ea','#ffffff','#1d3a30','#4c6b5f','#7da392','#cfe7db','#2f8a68'],['#14201b','#1d2d26','#253a31','#e0f2ea','#a3c4b6','#6b9885','#2f4a3f','#58c7a0','#7fe0bc']],
['Earth','Olive and clay, serif headings',['Merriweather','Lato','Courier Prime'],[6,8,10],7,1,'none',
 ['#f3eee3','#e7dfcc','#fbf8f0','#2a2a1c','#5e5a43','#847d5f','#d8cfb5','#6b7d2c','#56661f','#b0412a'],['#1a1c14','#262a1c','#2f3423','#e8e6d2','#b2af92','#7c7a5c','#3a3f2b','#a9bd5a','#bccf72']],
['Ink Mono','Greyscale with one vermilion accent',['IBM Plex Sans','IBM Plex Sans','IBM Plex Mono'],[2,3,4],6,1,'none',
 ['#fafafa','#efefef','#ffffff','#111111','#555555','#888888','#dddddd','#e8431c','#c2370f'],['#0b0b0b','#171717','#1f1f1f','#f0f0f0','#a0a0a0','#707070','#2c2c2c','#ff6a3d','#ff8a63']],
['Nordic','Frosty blue-grey, calm and quiet',['DM Sans','DM Sans','DM Mono'],[6,10,12],7,1,'none',
 ['#eceff4','#e5e9f0','#ffffff','#2e3440','#4c566a','#7b88a1','#d8dee9','#5e81ac','#456289'],['#2e3440','#3b4252','#434c5e','#eceff4','#bcc5d6','#7b88a1','#4c566a','#88c0d0','#88c0d0','#e8939b']],
['Solar','Solarized cream and teal-ink',['Source Sans 3','Source Sans 3','Source Code Pro'],[4,6,8],6,1,'none',
 ['#fdf6e3','#eee8d5','#fffdf4','#073642','#586e75','#839496','#e0dac4','#268bd2','#1c6aa3'],['#002b36','#073642','#0d3f4c','#eee8d5','#93a1a1','#657b83','#12485a','#268bd2','#5aaee8']],
['Sunset','Peach and coral, geometric, rounded',['Poppins','Poppins','Space Mono'],[10,14,18],9,0,'0 3px 10px rgba(180,70,40,.18)',
 ['#fff4ee','#ffe5d9','#ffffff','#3a1f1a','#7a4a3c','#b0796a','#f6d3c3','#e0502d','#b83a1a'],['#1f1210','#2e1c18','#3a241f','#ffe9e0','#e5b9a8','#a67463','#4a2e27','#ff7a50','#ff9d7a']],
['Ocean','Deep teal, clean humanist sans',['Manrope','Manrope','Roboto Mono'],[7,10,14],7,1,'none',
 ['#f3fafa','#e0f1f1','#ffffff','#0f2a2e','#436569','#6f9599','#cde6e6','#0f7c86'],['#0a1719','#112427','#183135','#dcf1f2','#9fc4c7','#5f8f93','#244246','#2cb5c0','#58d3dd']],
['Lavender','Soft purple pastel, geometric sans',['Outfit','Outfit','DM Mono'],[10,14,18],8,0,'0 2px 8px rgba(80,50,160,.16)',
 ['#f7f4fd','#ece6fa','#ffffff','#241b3d','#5b4f80','#8878b5','#ddd3f3','#6d4ccf','#5a3bb8'],['#14111f','#1e1a30','#271f3d','#ece6fb','#b5a9d9','#7b6ba8','#322a4d','#9b7df0','#b9a3ff']],
['Newsprint','Editorial serif, hairlines, no radius',['Playfair Display','Libre Franklin','Courier Prime'],[0,0,0],7,1,'none',
 ['#ffffff','#f2f2f0','#ffffff','#111111','#4d4d4d','#111111','#bbbbbb','#9b1111'],['#121212','#1c1c1a','#222222','#f4f4ef','#b8b8b0','#e8e8e0','#444444','#d94a4a','#ff8d8d']],
['Vampire','Purple and pink on charcoal',['Fira Sans','Fira Sans','Fira Code'],[6,8,12],7,1,'none',
 ['#f8f7fc','#ecebf5','#ffffff','#282a36','#5a5d78','#8085a8','#dcdbec','#a3338f','#8e2b7c'],['#282a36','#343746','#3d4055','#f8f8f2','#bdc0d6','#7e82a3','#44475a','#bd93f9','#bd93f9','#ff8a80']],
['Forest','Deep greens, sturdy grotesk',['Work Sans','Work Sans','Roboto Mono'],[6,8,10],7,1,'none',
 ['#f1f6f1','#e0ebe0','#ffffff','#14291a','#46614b','#6f8f75','#ccdccd','#1f6b3a'],['#0d1a11','#15271a','#1c3322','#e2f0e4','#a0bfa6','#5f8a68','#264030','#46b36b','#6fd18f']],
['Brutalist','Hard borders, offset shadows, yellow',['Space Grotesk','Space Grotesk','Space Mono'],[0,0,0],8,2,'3px 3px 0 var(--ink)',
 ['#fffbe6','#fff1a8','#ffffff','#000000','#333333','#000000','#000000','#ffd60a','#000000','#c00000'],['#111111','#1d1d1d','#262626','#ffffff','#d0d0d0','#ffffff','#ffffff','#ffd60a','#ffd60a']],
['Soft','Low-edge surfaces lifted by big shadows',['Figtree','Figtree','Fira Mono'],[12,18,24],10,0,'0 6px 16px rgba(60,70,100,.22)',
 ['#e8ecf1','#eef1f5','#f6f8fb','#2a3140','#5a6478','#8b95a8','#d5dae3','#5b6cf0','#4757d6'],['#1e222b','#252a35','#2b313e','#e4e8f0','#a5aec0','#6b7587','#303644','#7c8cff','#a0abff']],
['Rose','Dusty rose, serif heads, warm',['Lora','Karla','Inconsolata'],[8,12,16],8,1,'none',
 ['#fdf3f5','#f8e3e8','#ffffff','#35161f','#7a4352','#b0788a','#f0cfd7','#c2305a','#a8234a'],['#1d1014','#2b1920','#36212a','#fbe6ec','#e3b3c1','#a8697e','#452a34','#f0668f','#ff8fb0']],
['Amber','Amber console on black, parchment light',['IBM Plex Mono','IBM Plex Mono','IBM Plex Mono'],[2,3,4],5,1,'none',
 ['#f7f0dc','#ede2c2','#fffaea','#2a1d00','#6b5200','#8a6d1a','#dccfa6','#a86200','#8a5000'],['#0c0a04','#17130a','#1f190c','#ffcf66','#cfa24a','#8a6a22','#2c240f','#ffb000','#ffb000','#ff8a65']],
['Zinc','Neutral zinc greys, near-black primary, compact',['Geist','Geist','Geist Mono'],[6,8,10],6,1,'0 1px 2px rgba(0,0,0,.05)',
 ['#ffffff','#fafafa','#ffffff','#09090b','#71717a','#8e8e96','#e4e4e7','#18181b','#18181b','#dc2626'],['#09090b','#18181b','#27272a','#fafafa','#a1a1aa','#71717a','#27272a','#fafafa','#fafafa','#f87171']],
];
// per-palette explicit accent-hover, for a palette whose 12% mix is invisible (near-black or near-white accent)
const AH={Zinc:{light:'#27272a',dark:'#e4e4e7'}};
const keys=['p','s','r','i','d','b','v','a','at','red'];
const fams=new Set();
const out=[];const report=[];
T.forEach((t,n)=>{
 const [name,desc,fonts,rad,pad,bw,sh,L,D]=t;fonts.forEach(f=>fams.add(f));
 const toks={};
 for(const [mode,arr] of [['light',L],['dark',D]]){
  const o={};keys.forEach((k,i)=>o[k]=arr[i]);
  const m=mode=='light'?'L':'D',away=mode=='light'?'#000000':'#ffffff';
  const nm=`${n+1} ${name}`;
  o.red=o.red||(mode=='light'?'#b3261e':'#f2918a');
  const bgs=()=>[o.p,o.s,o.r];
  o.i=fix(o.i,bgs(),7,away,'ink',nm,mode);
  o.d=fix(o.d,bgs(),4.5,away,'ink-dim',nm,mode);
  o.b=fix(o.b,bgs(),3,away,'border',nm,mode);
  o.red=fix(o.red,bgs(),4.5,away,'red',nm,mode);
  o.at=o.at||o.a;
  // accent fill: pick label colour, then fix fill
  let on=cr(o.a,'#ffffff')>=cr(o.a,'#111111')?'#ffffff':'#111111';
  if(Math.max(cr(o.a,'#ffffff'),cr(o.a,'#111111'))<4.5){const toward=on=='#ffffff'?'#000000':'#ffffff';const old=o.a;o.a=fix(o.a,[on],4.5,toward,'accent fill',nm,mode);}
  o.on=on;
  o.at=fix(o.at,bgs(),4.5,away,'accent-text',nm,mode);
  o.f=fix(o.at,bgs(),3,away,'focus-ring',nm,mode);
  o.tone={};for(const k in TONES[m])o.tone[k]=fix(TONES[m][k],bgs(),4.5,away,'tone-'+k,nm,mode);
  // The hover fill moves the way that keeps the label readable: a white label wants a darker fill, a dark label a lighter one.
  // (Always darkening, as before, took a dark label on a light accent below AA: Soft 3.65, Pastel Mint 3.69, Ink Mono 3.78,
  // Nordic 3.80, Sunset 3.85, Solar 4.09.) Then the same fix() as every other pair, in case 12% is not enough.
  o.ah=mix(o.a,on=='#ffffff'?'#000000':'#ffffff',0.12);
  if(AH[name]&&AH[name][mode]){o.ah=AH[name][mode]}// explicit hover fill (Zinc: shadcn primary/90), still checked by fix() below
  o.ah=fix(o.ah,[on],4.5,on=='#ffffff'?'#000000':'#ffffff','accent hover',nm,mode);
  toks[mode]=o;
 }
 out.push({n:n+1,name,desc,fonts,rad,pad,bw,sh,toks});
});
const ld=(k)=>o=>`light-dark(${o.light[k]}, ${o.dark[k]})`;
function tokenCss(t,sel){const g=(k)=>`light-dark(${t.toks.light[k]}, ${t.toks.dark[k]})`;
 const tn=Object.keys(TONES.L).map(k=>`  --tone-${k}: light-dark(${t.toks.light.tone[k]}, ${t.toks.dark.tone[k]});`).join('\n');
 return `${sel} {
  --font-head: '${t.fonts[0]}', system-ui, sans-serif;
  --font-body: '${t.fonts[1]}', system-ui, sans-serif;
  --font-mono: '${t.fonts[2]}', ui-monospace, monospace;
  --page: ${g('p')};
  --surface: ${g('s')};
  --surface-raised: ${g('r')};
  --ink: ${g('i')};
  --ink-dim: ${g('d')};
  --border: ${g('b')};
  --divider: ${g('v')};
  --hover: rgba(127, 127, 127, 0.15);
  --selected: rgba(127, 127, 127, 0.2);
  --accent: ${g('a')};
  --accent-hover: ${g('ah')};
  --text-on-accent: ${g('on')};
  --accent-text: ${g('at')};
  --focus-ring: ${g('f')};
  --red: ${g('red')};
  --red-solid: #b3261e;
  --text-on-red: #ffffff;
${tn}
  --radius-s: ${t.rad[0]}px;
  --radius-m: ${t.rad[1]}px;
  --radius-l: ${t.rad[2]}px;
  --shadow-card: ${t.sh};
  --edge-width: ${t.bw}px;
}`}
function ratios(t){return['light','dark'].map(m=>{const o=t.toks[m];const w=Math.min(...Object.values(o.tone).map(c=>Math.min(cr(c,o.p),cr(c,o.s))));
 return `<tr><td>${m}</td><td>${cr(o.i,o.p).toFixed(2)}</td><td>${cr(o.d,o.s).toFixed(2)}</td><td>${cr(o.at,o.p).toFixed(2)}</td><td>${cr(o.on,o.a).toFixed(2)}</td><td>${cr(o.on,o.ah).toFixed(2)}</td><td>${cr(o.i,o.r).toFixed(2)}</td><td>${cr(o.d,o.r).toFixed(2)}</td><td>${cr(o.b,o.p).toFixed(2)}</td><td>${w.toFixed(2)}</td></tr>`}).join('')}
const esc=s=>s.replace(/&/g,'&amp;').replace(/</g,'&lt;');
const families=[...fams].map(f=>'family='+f.replace(/ /g,'+')+':wght@400;500;600;700').join('&');
const chip=(c,t)=>`<span class="chip" style="--tone:var(--tone-${c})"><i></i>${t}</span>`;
const cards=out.map(t=>{
 const sc=`.t${t.n}`;
 return `<article class="card t${t.n}">
<header class="meta"><h2><span class="num">${t.n}</span> ${t.name}</h2><p>${t.desc}</p><p class="fonts">Fonts: ${[...new Set(t.fonts)].join(', ')} | radius ${t.rad[1]}px | ${t.bw?t.bw+'px edges':'shadow'}</p></header>
<div class="screen" style="--pad:${t.pad}px">
<nav class="side"><b>Acme</b><span class="grp">Projects</span><a>huddle-go</a><a>docs-site</a><span class="grp">Sessions</span><a class="sel">Fix login</a><a>Add tests</a><a>Refactor db</a></nav>
<div class="main">
<section class="act"><h3>Activity</h3>
<div class="row"><span>Fix login bug</span>${chip('blue','running')}</div>
<div class="row"><span>Add tests</span>${chip('gray','queued')}</div>
<div class="row"><span>Update docs</span>${chip('green','done')}</div>
<div class="row"><span>Migrate db</span>${chip('red','failed')}</div></section>
<section class="thread"><h3>Fix login bug</h3>
<p class="msg user">Why does login return 500?</p>
<p class="msg agent">Checking the handler. The session cookie is nil.</p>
<pre class="tool">$ go test ./auth/...
ok  auth  0.4s</pre></section>
<div class="bar"><input placeholder="Message the agent" aria-label="Message"><button class="primary">Send</button><button class="danger">Stop</button></div>
</div></div>
<details><summary>Tokens and contrast</summary>
<table><thead><tr><th>mode</th><th>ink/page</th><th>dim/surf</th><th>acc-text/page</th><th>on-acc/acc</th><th>on-acc/hover</th><th>ink/raised</th><th>dim/raised</th><th>border/page</th><th>tones min</th></tr></thead><tbody>${ratios(t)}</tbody></table>
<pre class="code">${esc(tokenCss(t,':root'))}</pre></details>
</article>`}).join('\n');
const themeCss=out.map(t=>tokenCss(t,`.t${t.n}`)).join('\n');
const html=`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>huddle-go theme mockups</title>
<link rel="preconnect" href="https://fonts.googleapis.com"><link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?${families}&display=swap" rel="stylesheet">
<style>
:root{color-scheme:light dark;--bg:light-dark(#eceef2,#0c0d10);--fg:light-dark(#15171c,#eceef2);--fgd:light-dark(#4a505c,#a9afbb)}
:root[data-theme=light]{color-scheme:light}:root[data-theme=dark]{color-scheme:dark}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.4 system-ui,sans-serif}
.top{display:flex;flex-wrap:wrap;gap:12px;align-items:center;justify-content:space-between;padding:16px;position:sticky;top:0;background:var(--bg);z-index:5;border-bottom:1px solid light-dark(#cfd3db,#2a2d35)}
.top h1{font-size:18px;margin:0}.top p{margin:0;color:var(--fgd);font-size:13px}
#tg{font:inherit;padding:10px 16px;min-height:44px;border-radius:8px;border:2px solid var(--fg);background:var(--bg);color:var(--fg);cursor:pointer}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(100%,360px),1fr));gap:16px;padding:16px;max-width:1700px;margin:0 auto}
.card{background:var(--page);color:var(--ink);font-family:var(--font-body);border-radius:var(--radius-l);border:1px solid var(--divider);padding:12px;min-width:0;overflow:hidden;color-scheme:inherit}
${themeCss}
.meta h2{font:600 17px var(--font-head);margin:0 0 2px}.num{color:var(--accent-text)}
.meta p{margin:0;font-size:13px;color:var(--ink-dim)}.meta .fonts{font:11px var(--font-mono);margin:2px 0 8px}
.screen{display:grid;grid-template-columns:92px minmax(0,1fr);background:var(--surface);border:var(--edge-width) solid var(--border);border-radius:var(--radius-m);box-shadow:var(--shadow-card);overflow:hidden;font-size:12px;min-height:340px}
.screen:not([style*="x"]){}
.side{display:flex;flex-direction:column;gap:2px;padding:var(--pad);border-right:1px solid var(--divider);background:var(--surface-raised)}
.side b{font:700 13px var(--font-head);margin-bottom:4px}
.grp{font-size:10px;text-transform:uppercase;letter-spacing:.06em;color:var(--ink-dim);margin-top:6px}
.side a{padding:calc(var(--pad)*.6) calc(var(--pad)*.8);border-radius:var(--radius-s);color:var(--ink);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.side a.sel{background:var(--selected);color:var(--accent-text);font-weight:600}
.main{display:flex;flex-direction:column;gap:var(--pad);padding:var(--pad);min-width:0}
h3{font:600 13px var(--font-head);margin:0 0 4px}
.row{display:flex;justify-content:space-between;align-items:center;gap:6px;padding:calc(var(--pad)*.55) 0;border-bottom:1px solid var(--divider)}
.row span:first-child{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.chip{display:inline-flex;align-items:center;gap:4px;color:var(--tone);border:1px solid currentColor;border-radius:999px;padding:1px 7px;font-size:11px;font-weight:600;white-space:nowrap}
.chip i{width:6px;height:6px;border-radius:50%;background:currentColor}
.msg{margin:0 0 5px;padding:calc(var(--pad)*.7) var(--pad);border-radius:var(--radius-m);max-width:92%}
.msg.user{background:var(--accent);color:var(--text-on-accent);margin-left:auto}
.msg.agent{background:var(--surface-raised);border:1px solid var(--divider)}
.tool{margin:0;font:11px/1.4 var(--font-mono);background:var(--page);color:var(--ink);border:1px solid var(--border);border-radius:var(--radius-s);padding:calc(var(--pad)*.7) var(--pad);overflow:hidden;white-space:pre-wrap}
.bar{display:flex;gap:5px;margin-top:auto;flex-wrap:wrap}
input{flex:1 1 90px;min-width:0;font:inherit;color:var(--ink);background:var(--surface-raised);border:1px solid var(--border);border-radius:var(--radius-s);padding:calc(var(--pad)*.8) var(--pad)}
input::placeholder{color:var(--ink-dim);opacity:1}
button.primary,button.danger{font:600 12px var(--font-body);border:var(--edge-width) solid transparent;border-radius:var(--radius-s);padding:calc(var(--pad)*.8) calc(var(--pad)*1.5);cursor:pointer;box-shadow:var(--shadow-card)}
button.primary{background:var(--accent);color:var(--text-on-accent)}button.primary:hover{background:var(--accent-hover)}
button.danger{background:var(--red-solid);color:var(--text-on-red)}
.t5 button,.t17 button,.t14 button{border-color:var(--border)}
button:focus-visible,input:focus-visible{outline:2px solid var(--focus-ring);outline-offset:2px}
details{margin-top:8px;font-size:12px;color:var(--ink-dim)}summary{cursor:pointer;min-height:24px}
table{border-collapse:collapse;width:100%;font-size:10.5px;margin:6px 0}th,td{border:1px solid var(--divider);padding:2px 3px;text-align:left}
.code{max-height:220px;overflow:auto;background:var(--surface);color:var(--ink);padding:8px;border-radius:var(--radius-s);font:10.5px/1.4 ui-monospace,monospace;user-select:all}
@media(max-width:420px){.grid{padding:12px}}
</style></head><body>
<div class="top"><div><h1>huddle-go theme mockups</h1><p>21 themes, each with light and dark. Token names match ui/src/app.css.</p></div><button id="tg" type="button">Mode: system (tap to change)</button></div>
<main class="grid">
${cards}
</main>
<script>
(function(){var m=['system','light','dark'],i=0,b=document.getElementById('tg'),r=document.documentElement;
b.addEventListener('click',function(){i=(i+1)%3;if(m[i]=='system')r.removeAttribute('data-theme');else r.setAttribute('data-theme',m[i]);b.textContent='Mode: '+m[i]+' (tap to change)'})})();
</script></body></html>`;
fs.writeFileSync(path.join(__dirname,'index.html'),html);
console.log(fixes.length+' fixes');console.log(fixes.join('\n'));
// final verification: every text and control pair on every surface it can sit on, both modes.
// ui/src/lib/palette.contrast.test.ts re-derives these from the generated palettes.css, so the two cannot disagree quietly.
let bad=0;out.forEach(t=>['light','dark'].forEach(m=>{const o=t.toks[m];const surf=[['page',o.p],['surface',o.s],['raised',o.r]];
 const pairs=[[o.on,o.a,4.5,'on accent'],[o.on,o.ah,4.5,'on accent-hover']];
 for(const [n,bg] of surf){pairs.push([o.i,bg,4.5,'ink/'+n],[o.d,bg,4.5,'ink-dim/'+n],[o.at,bg,4.5,'accent-text/'+n],[o.b,bg,3,'border/'+n],[o.f,bg,3,'focus-ring/'+n],[o.red,bg,4.5,'red/'+n]);for(const k in o.tone)pairs.push([o.tone[k],bg,4.5,'tone-'+k+'/'+n])}
 pairs.forEach(([a,b,min,label])=>{if(cr(a,b)<min){bad++;console.log('FAIL',t.name,m,label,a,b,cr(a,b).toFixed(2))}})}));
console.log('fails',bad);
