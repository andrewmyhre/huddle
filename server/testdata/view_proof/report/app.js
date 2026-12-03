document.getElementById('js').textContent = 'js ran';
fetch('data.json').then(r => r.json()).then(
  d => { document.getElementById('fetch').textContent = 'fetch ok ' + d.n; },
  e => { document.getElementById('fetch').textContent = 'fetch blocked ' + e.name; });
