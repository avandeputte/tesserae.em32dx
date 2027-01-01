// The setup page. It only talks to the program that served it, on this
// computer. Everything shown comes from GET /api/state; text is set with
// textContent, never as HTML.
(function () {
  'use strict';
  var token = document.querySelector('meta[name="setup-token"]').content;
  var $ = function (id) { return document.getElementById(id); };
  var state = null;
  var busy = '';          // what is running now, shown under the button
  var waitingTab = null;  // the Samsung tab opened by a click
  var touched = false;    // the person has typed since the last save

  function api(method, path, body) {
    return fetch('/api/' + path, {
      method: method,
      headers: { 'X-Setup-Token': token, 'Content-Type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (res) {
      return res.json().then(function (data) {
        if (data.state) { state = data.state; }
        if (!res.ok) { throw new Error(data.error || ('The program answered ' + res.status)); }
        return data;
      });
    });
  }

  function duidList() {
    return $('duids').value.split(/[\s,;]+/).filter(function (s) { return s; });
  }

  function when(iso) {
    var d = new Date(iso);
    return d.toLocaleDateString(undefined, { day: 'numeric', month: 'long', year: 'numeric' });
  }
  function clock(iso) {
    return new Date(iso).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit', second: '2-digit' });
  }
  function plural(n, one) { return n + ' ' + one + (n === 1 ? '' : 's'); }

  function step(id, cls, text) {
    var li = $(id);
    li.className = cls;
    li.querySelector('.what').textContent = text;
  }

  function needCerts(s) {
    return !s.author.present || !s.distributor.present || s.distributor.expired || !s.distributor.covers;
  }

  function render() {
    var s = state;
    if (!s) { return; }
    $('app-version').textContent = s.app.version;
    $('data-dir').textContent = s.dataDir;
    if (!touched && document.activeElement !== $('duids') && document.activeElement !== $('server')) {
      $('duids').value = s.settings.duids.join('\n');
      $('server').value = s.settings.serverUrl || '';
    }
    $('read-row').hidden = !s.sdb;
    $('find-with-sdb').hidden = !s.sdb;
    $('find-without-sdb').hidden = s.sdb;

    var need = needCerts(s);

    // sign-in
    if (s.signIn.state === 'done') {
      step('st-signin', 'ok', 'Signed in' + (s.signIn.email ? ' as ' + s.signIn.email : '') + '. Forgotten when this program closes.');
    } else if (s.signIn.state === 'waiting') {
      step('st-signin', 'busy', 'Waiting for you in the Samsung tab. Sign in there, then come back.');
    } else if (s.signIn.state === 'failed') {
      step('st-signin', 'bad', 'The sign-in did not complete: ' + s.signIn.error + '.');
    } else if (need) {
      step('st-signin', '', 'Needed once, to get the certificates.');
    } else {
      step('st-signin', 'ok', 'Not needed now: your certificates are still good.');
    }

    // certificates
    var d = s.distributor, a = s.author;
    if (a.problem || d.problem) {
      step('st-certs', 'bad', a.problem || d.problem);
    } else if (!d.present) {
      step('st-certs', '', a.present ? 'The author certificate is here. The certificate that names your panel is still to come.' : 'None yet.');
    } else if (d.expired) {
      step('st-certs', 'warn', 'The certificate for your panel ran out on ' + when(d.notAfter) + '. Sign in to renew it.');
    } else if (!d.covers) {
      step('st-certs', 'warn', 'The certificate names ' + plural(d.duids.length, 'panel') + ' (' + d.duids.join(', ') + ') but not every ID above. Sign in to get one that does.');
    } else {
      step('st-certs', d.daysLeft < 30 ? 'warn' : 'ok',
        'Partner certificate for ' + plural(d.duids.length, 'panel') + ', good until ' + when(d.notAfter) +
        ' (' + plural(d.daysLeft, 'day') + '). Issued by "' + d.issuer + '".');
    }

    // package
    var p = s.package;
    if (!p.present) {
      step('st-build', '', 'Not built yet.');
    } else if (p.stale) {
      step('st-build', 'warn', 'Version ' + p.version + ' was built for other answers than the ones above. Build it again.');
    } else {
      step('st-build', 'ok', 'Version ' + p.version + ', ' + p.size.toLocaleString() + ' bytes, built ' + when(p.builtAt) + ' at ' + clock(p.builtAt) + '.');
    }

    var go = $('go');
    go.disabled = !!busy;
    go.textContent = need ? (s.signIn.state === 'done' ? 'Get the certificates and build' : 'Sign in with Samsung and build')
      : (p.present && !p.stale ? 'Build again' : 'Build');
    $('renew').hidden = need || !!busy;
    $('busy').hidden = !busy;
    $('busy').textContent = busy;

    // install
    $('s-install').hidden = !p.present;
    if (p.present) {
      var ul = $('addresses');
      ul.textContent = '';
      s.install.addresses.forEach(function (addr) {
        var li = document.createElement('li');
        var code = document.createElement('code');
        code.textContent = addr;
        var b = document.createElement('button');
        b.type = 'button'; b.className = 'secondary'; b.textContent = 'Copy';
        b.addEventListener('click', function () {
          navigator.clipboard.writeText(addr).then(function () { b.textContent = 'Copied'; setTimeout(function () { b.textContent = 'Copy'; }, 1500); });
        });
        li.appendChild(code); li.appendChild(b); ul.appendChild(li);
      });
      if (!s.install.addresses.length) {
        var none = document.createElement('li');
        none.textContent = 'This computer has no network address a panel could reach.';
        ul.appendChild(none);
      }
      $('install-status').textContent = s.install.running
        ? 'Serving now, for as long as this program stays open.' + (s.install.addresses.length > 1 ? ' Use the address on the same network as the panel.' : '')
        : 'Not serving yet. Press the button above to build and serve.';
      var hits = $('hits');
      hits.textContent = '';
      var list = s.install.hits.slice().reverse();
      if (!list.length) {
        var li0 = document.createElement('li');
        li0.textContent = 'Nothing yet. The panel asks when it starts.';
        hits.appendChild(li0);
      }
      list.forEach(function (h) {
        var li = document.createElement('li');
        var ok = h.status >= 200 && h.status < 300;
        if (ok) { li.className = 'got'; }
        li.textContent = clock(h.at) + '  ' + h.from + (ok ? ' fetched ' : ' asked for ') + h.file + (ok ? '' : ' (answer ' + h.status + ')');
        hits.appendChild(li);
      });
    }
  }

  function showError(err) {
    var el = $('error');
    el.hidden = !err;
    el.textContent = err ? (err.message || String(err)) : '';
  }

  function setBusy(text) { busy = text; render(); }

  function save() {
    return api('POST', 'settings', { serverUrl: $('server').value, duids: duidList() }).then(function (r) { touched = false; return r; });
  }

  function waitForSignIn() {
    return new Promise(function (resolve, reject) {
      (function poll() {
        api('GET', 'state').then(function () {
          render();
          if (state.signIn.state === 'done') { resolve(); }
          else if (state.signIn.state === 'waiting') { setTimeout(poll, 1000); }
          else { reject(new Error('The Samsung sign-in did not complete' + (state.signIn.error ? ': ' + state.signIn.error : '') + '. Press the button to try again.')); }
        }, reject);
      })();
    });
  }

  // run does everything that is still missing, in order.
  function run(fresh) {
    showError(null);
    var mustSignIn = (fresh || needCerts(state)) && state.signIn.state !== 'done';
    // A new tab has to be opened inside the click, or the browser blocks it.
    waitingTab = mustSignIn ? window.open('', '_blank') : null;
    setBusy('Saving your answers…');
    var p = save().then(function () {
      if (!(fresh || needCerts(state))) { return null; }
      var signedIn = Promise.resolve();
      if (state.signIn.state !== 'done') {
        signedIn = api('POST', 'signin').then(function (r) {
          if (waitingTab) { waitingTab.opener = null; waitingTab.location = r.url; }
          else { window.open(r.url, '_blank', 'noopener'); }
          waitingTab = null;
          setBusy('Waiting for the Samsung sign-in…');
          return waitForSignIn();
        });
      }
      return signedIn.then(function () {
        setBusy('Asking Samsung for the certificates. This can take a minute…');
        return api('POST', 'certificates');
      });
    }).then(function () {
      setBusy('Building and signing the app…');
      return api('POST', 'build');
    }).then(function () {
      setBusy('Starting the install address…');
      return api('POST', 'install/start');
    });
    p.then(function () { setBusy(''); $('s-install').scrollIntoView({ behavior: 'smooth', block: 'start' }); },
      function (err) {
        if (waitingTab) { waitingTab.close(); waitingTab = null; }
        setBusy('');
        showError(err);
      });
  }

  function download(path, name) {
    fetch('/api/' + path, { headers: { 'X-Setup-Token': token } }).then(function (res) {
      if (!res.ok) { throw new Error('That file is not there yet. Build the app first.'); }
      return res.blob();
    }).then(function (blob) {
      var a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = name;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(function () { URL.revokeObjectURL(a.href); }, 1000);
    }).catch(showError);
  }

  $('go').addEventListener('click', function () { run(false); });
  $('renew').addEventListener('click', function () { run(true); });
  $('duids').addEventListener('input', function () { touched = true; });
  $('server').addEventListener('input', function () { touched = true; });
  $('dl-package').addEventListener('click', function () { download('file/package', state.install.file); });
  $('dl-sssp').addEventListener('click', function () { download('file/sssp_config.xml', 'sssp_config.xml'); });
  $('read-duid').addEventListener('click', function () {
    var btn = $('read-duid'), note = $('read-note');
    btn.disabled = true;
    note.hidden = false;
    note.textContent = 'Asking the panel…';
    api('POST', 'duid', { address: $('panel-ip').value }).then(function (r) {
      var have = duidList();
      if (have.indexOf(r.duid) < 0) { have.push(r.duid); }
      $('duids').value = have.join('\n');
      touched = true;
      note.textContent = 'The panel says its ID is ' + r.duid + '.';
    }, function (err) { note.textContent = err.message; }).then(function () { btn.disabled = false; });
  });

  function refresh() {
    api('GET', 'state').then(render, function () { /* the program has closed */ });
  }
  refresh();
  setInterval(function () { if (!busy) { refresh(); } }, 3000);
})();
