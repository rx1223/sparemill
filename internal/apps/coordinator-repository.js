(() => {
  // A fragment-only navigation would keep the pre-installation page.
  const refresh = document.querySelector('[data-refresh-github]');
  if (refresh && location.search) refresh.search = '';

  const setup = document.querySelector('[data-github-setup]');
  if (setup) {
    const account = setup.querySelector('select[name="account_type"]');
    if (account) {
      const organization = setup.elements.namedItem('organization');
      function showOrganization() {
        organization.required = account.value === 'organization';
        organization.disabled = organization.parentElement.hidden = !organization.required;
      }
      account.addEventListener('change', showOrganization);
      window.addEventListener('pageshow', showOrganization);
      showOrganization();
    }

    // GitHub opens in a separate tab. Follow only this setup, and leave the
    // refresh link in charge if there are unsaved edits elsewhere on the page.
    const pending = ['creating', 'exchanging', 'installing'];
    let watching = pending.includes(setup.dataset.stage);
    let edited = false;
    document.addEventListener('input', event => {
      if (watching || !setup.contains(event.target)) edited = true;
    });
    async function checkSetup() {
      if (!watching || edited || !setup.closest('details').open) return;
      if (!document.hidden) {
        try {
          const response = await fetch('/github-setup-status', { cache: 'no-store', redirect: 'error' });
          if (!response.ok) return;
          const status = await response.json();
          if (edited || !setup.closest('details').open) return;
          if (status.stage !== setup.dataset.stage || (status.connection_id || '') !== setup.dataset.connected || status.error) {
            if (status.stage === 'connected') refresh.hash = 'repos-' + status.connection_id;
            location.replace(refresh.href);
            return;
          }
          watching = pending.includes(status.stage);
        } catch {
          // The administrator can still refresh the connection manually.
          return;
        }
      }
      if (watching) setTimeout(checkSetup, 2500);
    }
    if (watching) setTimeout(checkSetup, 1500);
    setup.addEventListener('submit', event => {
      if (event.submitter?.hasAttribute('formaction') || watching) return;
      watching = true;
      setTimeout(checkSetup, 1500);
    });
  }

  for (const form of document.querySelectorAll('[data-github-key]')) {
    const file = form.querySelector('[type="file"]');
    const inspect = form.querySelector('[data-inspect]');
    const identifier = form.elements.namedItem('identifier');
    const installation = form.elements.namedItem('installation_id');
    const submit = form.querySelector('[type="submit"]');
    const status = form.querySelector('[data-key-status]');
    let busy = false;

    function reset() {
      status.textContent = '';
      if (installation) {
        installation.replaceChildren();
        installation.disabled = installation.parentElement.hidden = true;
      }
      submit.disabled = Boolean(inspect);
    }

    function showInstallations(app) {
      const rows = app.installations;
      if (!Array.isArray(rows) || !rows.some(row => !row.suspended)) {
        status.textContent = installation.dataset.unavailable;
        return;
      }
      status.textContent = app.app_slug + ' · App ID ' + app.app_id;
      if (rows.length > 1) installation.add(new Option(installation.dataset.select, ''));
      for (const row of rows) {
        const suffix = row.suspended ? ' · ' + installation.dataset.suspended : '';
        const option = new Option(row.owner + ' · ' + row.id + suffix, row.id);
        option.disabled = row.suspended;
        installation.add(option);
      }
      installation.parentElement.hidden = false;
    }

    async function send(preview) {
      if (busy) return;
      if (preview) reset();
      if ((!preview && submit.disabled) || !form.reportValidity()) return;
      const selected = file.files[0];
      const fields = new URLSearchParams();
      if (identifier) fields.set('identifier', identifier.value);
      if (installation && !preview) fields.set('installation_id', installation.value);
      if (!inspect) fields.set('id', form.elements.namedItem('id').value);
      busy = submit.disabled = file.disabled = true;
      if (inspect) inspect.disabled = identifier.disabled = installation.disabled = true;
      status.textContent = status.dataset.busy;
      try {
        // The file has no form name. Only the local POST body receives the PEM.
        // Never follow a redirect with the original key-bearing request.
        try {
          if (!selected || !selected.size || selected.size > 32 * 1024) throw new Error();
          const decoder = new TextDecoder('utf-8', { fatal: true });
          fields.set('pem', decoder.decode(await selected.arrayBuffer()));
        } catch {
          status.textContent = status.dataset.invalid;
          return;
        }
        const response = await fetch(preview ? inspect.dataset.inspect : form.action, {
          method: 'POST', body: fields, mode: 'same-origin', redirect: 'manual', cache: 'no-store',
        });
        if (preview) {
          const result = await response.json();
          if (response.ok) showInstallations(result);
          else status.textContent = result.error || status.dataset.failed;
        } else if (response.type === 'opaqueredirect') {
          location.replace(location.search ? '/#github-connections' : '/?refresh=github#github-connections');
        } else {
          status.textContent = response.headers.get('content-type')?.startsWith('text/plain')
            ? await response.text() : status.dataset.failed;
        }
      } catch {
        status.textContent = status.dataset.failed;
      } finally {
        busy = file.disabled = false;
        if (!preview || installation.parentElement.hidden) file.value = '';
        if (inspect) {
          inspect.disabled = identifier.disabled = false;
          installation.disabled = installation.parentElement.hidden;
        }
        submit.disabled = Boolean(installation && !installation.value);
      }
    }

    if (inspect) {
      inspect.disabled = false;
      inspect.addEventListener('click', () => send(true));
      identifier.addEventListener('input', reset);
      installation.addEventListener('change', () => { submit.disabled = !installation.value; });
    }
    file.addEventListener('change', reset);
    window.addEventListener('pagehide', () => { file.value = ''; reset(); });
    form.addEventListener('submit', event => { event.preventDefault(); send(false); });
    reset();
  }

  for (const form of document.querySelectorAll('[data-app-repos]')) {
    const load = form.querySelector('[data-load-repos]');
    const choices = form.querySelector('[data-repo-choices]');
    const status = form.querySelector('[role="status"]');
    const submit = form.querySelector('[type="submit"]');
    const manual = choices.querySelector('textarea');
    const id = form.elements.namedItem('id').value;
    load.hidden = false;
    choices.hidden = manual.disabled = submit.disabled = true;
    load.addEventListener('click', async () => {
      load.disabled = submit.disabled = true;
      status.textContent = status.dataset.loading;
      try {
        const response = await fetch('/app-repositories', {
          method: 'POST',
          body: new URLSearchParams({ id }),
        });
        if (!response.ok) throw new Error();
        const { repositories } = await response.json();
        if (!Array.isArray(repositories)) throw new Error();
        choices.replaceChildren();
        for (const repository of repositories) {
          const input = document.createElement('input');
          input.type = 'checkbox';
          input.name = 'repositories';
          input.value = repository;
          const label = document.createElement('label');
          label.append(input, ' ' + repository);
          choices.append(label);
        }
        choices.hidden = !repositories.length;
        status.textContent = repositories.length ? status.dataset.prompt : status.dataset.empty;
      } catch {
        status.textContent = status.dataset.failure;
        choices.replaceChildren();
        choices.hidden = true;
      } finally {
        load.disabled = false;
      }
    });
    choices.addEventListener('change', () => {
      submit.disabled = load.disabled || !choices.querySelector('input:checked');
    });
    if (form.closest('details').open) load.click();
  }

  const section = document.getElementById('repo-setup');
  for (const button of section.querySelectorAll('[data-copy-yaml]')) {
    const field = document.getElementById(button.dataset.copyYaml);
    const result = button.nextElementSibling;
    if (!field?.readOnly || field.tagName !== 'TEXTAREA' || !result) continue;
    button.hidden = false;
    button.addEventListener('click', async () => {
      result.textContent = '';
      try {
        await navigator.clipboard.writeText(field.value);
        result.textContent = result.dataset.success;
      } catch {
        field.select();
        result.textContent = result.dataset.manual;
      }
    });
  }
  const repository = section.querySelector('[name="repository"]');
  const grammar = new RegExp(repository.dataset.pattern, 'i');
  const links = section.querySelector('#token-links');
  const retry = section.querySelector('[name="autoRetryRunnerLoss"]');
  const hosted = section.querySelector('[name="hostedFallback"]');
  const smart = section.querySelector('[name="smartFallback"]');
  const workflowRead = section.querySelector('#token-workflow-read');
  const writeLink = section.querySelector('#token-with-smoke');
  const hint = section.querySelector('#token-hint');
  const chosen = section.querySelector('#token-repository');

  function update() {
    const input = repository.value.trim();
    const match = grammar.exec(input);
    let name = match ? match[3] : '';
    if (match && match[1] && name.endsWith('.git')) name = name.slice(0, -4);
    const valid = Boolean(name && name !== '.' && name !== '..');
    const problem = '请粘贴 github.com 仓库首页或克隆地址，也可以填 owner/repo。';
    repository.setCustomValidity(input && !valid ? problem : '');
    hint.textContent = input && !valid ? problem : '填写仓库后会显示预填权限的 GitHub 链接。';
    links.hidden = !valid;
    section.querySelector('#token-daily-option').hidden = retry.checked;
    writeLink.textContent = retry.checked ? '创建接单、验收和失联重试令牌' : '创建接单和一键验收令牌';
    hint.hidden = valid;
    for (const link of links.querySelectorAll('[data-actions]')) {
      if (!valid) {
        link.removeAttribute('href');
        continue;
      }
      const slug = match[2] + '/' + name;
      const url = new URL('https://github.com/settings/personal-access-tokens/new');
      url.searchParams.set('name', ('SpareMill - ' + name).slice(0, 40));
      url.searchParams.set('target_name', match[2]);
      url.searchParams.set('administration', 'write');
      url.searchParams.set('actions', link.dataset.actions);
      if (hosted.checked) url.searchParams.set('actions_variables', 'write');
      if (smart.checked) url.searchParams.set('statuses', 'write');
      if (workflowRead.checked || smart.checked) url.searchParams.set('contents', 'read');
      link.href = url.href;
      chosen.textContent = slug;
    }
  }
  function revealSection() {
    const target = document.getElementById(location.hash.slice(1));
    if (target?.tagName === 'DETAILS') target.open = true;
  }
  repository.addEventListener('input', update);
  retry.addEventListener('change', update);
  hosted.addEventListener('change', update);
  smart.addEventListener('change', update);
  workflowRead.addEventListener('change', update);
  window.addEventListener('pageshow', update);
  window.addEventListener('hashchange', revealSection);
  revealSection();
  update();
})();
