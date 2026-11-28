(function () {
  const avatars = ['fox', 'cat', 'robot', 'knight', 'astronaut', 'dragon'];
  let selectedAvatar = 'fox';
  let discoveredChat = null;

  const el = (id) => document.getElementById(id);

  function setStatus(id, msg, ok) {
    const node = el(id);
    node.textContent = msg || '';
    node.className = 'status ' + (msg ? (ok ? 'ok' : 'err') : '');
  }

  async function api(path, opts) {
    const res = await fetch(path, opts);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || ('HTTP ' + res.status));
    }
    return data;
  }

  function renderAvatars() {
    const grid = el('avatarGrid');
    grid.innerHTML = '';
    avatars.forEach((id) => {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'avatar-opt' + (selectedAvatar === id ? ' active' : '');
      btn.textContent = id;
      btn.onclick = () => {
        selectedAvatar = id;
        renderAvatars();
      };
      grid.appendChild(btn);
    });
  }

  function renderContacts(contacts) {
    const ul = el('contactsList');
    ul.innerHTML = '';
    if (!contacts || contacts.length === 0) {
      const li = document.createElement('li');
      li.innerHTML = '<span class="muted">No contacts added yet.</span>';
      ul.appendChild(li);
      return;
    }
    contacts.forEach((c) => {
      const li = document.createElement('li');
      const kind = c.public_key ? ('Handheld Mesh (' + (c.presence || 'OFFLINE') + ')') : ('Telegram Chat ' + c.chat_id);
      const left = document.createElement('div');
      left.innerHTML = '<strong>' + escapeHtml(c.name) + '</strong><br><span class="muted">' + escapeHtml(kind) + '</span>';
      const del = document.createElement('button');
      del.type = 'button';
      del.className = 'btn small danger';
      del.textContent = 'Remove';
      del.onclick = async () => {
        await api('/api/contacts', {
          method: 'DELETE',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ name: c.name, chat_id: c.chat_id || 0, public_key: c.public_key || '' })
        });
        await loadStatus();
      };
      li.appendChild(left);
      li.appendChild(del);
      ul.appendChild(li);
    });
  }

  function renderNearby(peers) {
    const ul = el('nearbyList');
    ul.innerHTML = '';
    if (!peers || peers.length === 0) {
      const li = document.createElement('li');
      li.innerHTML = '<span class="muted">No nearby handhelds found on Wi-Fi yet. Keep both devices open on the setup screen.</span>';
      ul.appendChild(li);
      return;
    }
    peers.forEach((p) => {
      const li = document.createElement('li');
      const left = document.createElement('div');
      const addrLabel = p.lan_ip + (p.web_port && p.web_port !== 8080 ? ':' + p.web_port : '');
      left.innerHTML = '<strong>' + escapeHtml(p.name) + '</strong><br><span class="muted">' + escapeHtml(addrLabel) + '</span>';
      const right = document.createElement('div');
      right.className = 'row-inline';
      const pinInput = document.createElement('input');
      pinInput.type = 'text';
      pinInput.maxLength = 4;
      pinInput.placeholder = '4-digit PIN';
      pinInput.style.width = '110px';
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn primary small';
      btn.textContent = 'Pair';
      btn.onclick = async () => {
        try {
          await api('/api/pair', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ mode: 'lan', lan_ip: p.lan_ip, web_port: p.web_port || 8080, pin: pinInput.value.trim(), name: p.name })
          });
          setStatus('pairStatus', 'Paired with ' + p.name + '!', true);
          await loadStatus();
        } catch (err) {
          setStatus('pairStatus', err.message, false);
        }
      };
      right.appendChild(pinInput);
      right.appendChild(btn);
      li.appendChild(left);
      li.appendChild(right);
      ul.appendChild(li);
    });
  }

  async function loadStatus() {
    const st = await api('/api/status');
    el('profileName').value = st.profile_name || '';
    selectedAvatar = (st.profile_avatar || 'preset:fox').replace(/^preset:/, '');
    el('broadcastLanName').checked = !!st.broadcast_lan_name;
    renderAvatars();
    if (st.has_bot_token && !el('botToken').value) {
      el('botToken').placeholder = 'Bot token saved (enter new token to replace)';
    }
    el('myPin').textContent = st.pairing_pin || '----';
    el('myInviteLink').value = st.invite_link || '';
    el('deviceMeta').textContent = 'URL: ' + (st.setup_url || '-') + ' | Mesh IPv6: ' + (st.ygg_ipv6 || 'offline');
    el('groupChatEnabled').checked = !!st.group_chat_enabled;
    renderContacts(st.contacts || []);
    renderGroupMembers(st.contacts || [], st.group_members || []);
    renderNearby(st.nearby || []);
  }

  function renderGroupMembers(contacts, groupMembers) {
    const ul = el('groupMembersList');
    ul.innerHTML = '';
    const selected = new Set((groupMembers || []).map((k) => String(k || '').trim().toLowerCase()));
    const handhelds = (contacts || []).filter((c) => !!c.public_key);
    if (handhelds.length === 0) {
      const li = document.createElement('li');
      li.innerHTML = '<span class="muted">Pair at least one friend handheld in Step 3 to add Group Channel members.</span>';
      ul.appendChild(li);
      return;
    }
    handhelds.forEach((c) => {
      const pk = String(c.public_key || '').trim().toLowerCase();
      const li = document.createElement('li');
      const label = document.createElement('label');
      label.style.display = 'flex';
      label.style.alignItems = 'center';
      label.style.gap = '10px';
      label.style.cursor = 'pointer';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.className = 'group-member-cb';
      cb.value = pk;
      cb.checked = selected.has(pk);
      cb.style.width = 'auto';
      const text = document.createElement('span');
      text.innerHTML = '<strong>' + escapeHtml(c.name) + '</strong> <span class="muted">(' + escapeHtml(c.presence || 'OFFLINE') + ')</span>';
      label.appendChild(cb);
      label.appendChild(text);
      li.appendChild(label);
      ul.appendChild(li);
    });
  }

  async function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (_) {}
    }
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand('copy');
    } catch (_) {}
    document.body.removeChild(ta);
    return ok;
  }

  function escapeHtml(s) {
    return String(s || '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }

  el('saveProfileBtn').onclick = async () => {
    try {
      await api('/api/profile', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          profile_name: el('profileName').value.trim(),
          profile_avatar: 'preset:' + selectedAvatar,
          broadcast_lan_name: el('broadcastLanName').checked
        })
      });
      setStatus('profileStatus', 'Profile saved.', true);
      await loadStatus();
    } catch (err) {
      setStatus('profileStatus', err.message, false);
    }
  };

  el('testBotBtn').onclick = async () => {
    try {
      const tok = el('botToken').value.trim();
      const res = await api('/api/test-bot', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ bot_token: tok })
      });
      setStatus('botStatus', 'Bot connected: @' + res.username + ' (' + res.first_name + ')', true);
    } catch (err) {
      setStatus('botStatus', err.message, false);
    }
  };

  el('discoverBtn').onclick = async () => {
    const btn = el('discoverBtn');
    btn.disabled = true;
    setStatus('botStatus', 'Waiting for /start in Telegram (up to 30s)...', true);
    try {
      const tok = el('botToken').value.trim();
      const res = await api('/api/discover-chat', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ bot_token: tok })
      });
      discoveredChat = res;
      el('discName').textContent = res.name;
      el('discMeta').textContent = ' (chat_id: ' + res.chat_id + (res.username ? ', @' + res.username : '') + ')';
      el('parentNick').value = res.name;
      el('discoveredBox').classList.remove('hidden');
      setStatus('botStatus', 'Found Telegram message! Confirm display name and tap Add Contact.', true);
    } catch (err) {
      setStatus('botStatus', err.message, false);
    } finally {
      btn.disabled = false;
    }
  };

  el('addParentBtn').onclick = async () => {
    if (!discoveredChat) return;
    try {
      await api('/api/contacts/telegram', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: el('parentNick').value.trim() || discoveredChat.name,
          chat_id: discoveredChat.chat_id,
          bot_token: el('botToken').value.trim()
        })
      });
      el('discoveredBox').classList.add('hidden');
      discoveredChat = null;
      setStatus('botStatus', 'Telegram contact added!', true);
      await loadStatus();
    } catch (err) {
      setStatus('botStatus', err.message, false);
    }
  };

  el('refreshNearbyBtn').onclick = async () => {
    const res = await api('/api/nearby');
    renderNearby(res.nearby || []);
  };

  el('copyInviteBtn').onclick = async () => {
    const inp = el('myInviteLink');
    const link = inp.value.trim();
    if (!link) {
      setStatus('pairStatus', 'Invite link is not ready yet.', false);
      return;
    }
    inp.select();
    await copyText(link);
    setStatus('pairStatus', 'Invite link copied!', true);
  };

  el('shareInviteBtn').onclick = async () => {
    const inviteLink = el('myInviteLink').value.trim();
    if (!inviteLink) {
      setStatus('pairStatus', 'Invite link is not ready yet.', false);
      return;
    }
    if (typeof navigator.share === 'function') {
      try {
        await navigator.share({
          title: 'QuestCall Friend Invite',
          text: 'Add me on QuestCall:',
          url: inviteLink
        });
        setStatus('pairStatus', 'Invite shared!', true);
        return;
      } catch (err) {
        if (err && err.name === 'AbortError') {
          return;
        }
      }
    }
    await copyText('Add me on QuestCall: ' + inviteLink);
    setStatus('pairStatus', 'Invite copied to clipboard', true);
  };

  el('pairLinkBtn').onclick = async () => {
    try {
      await api('/api/pair', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode: 'link', link: el('friendLink').value.trim(), name: el('friendName').value.trim() })
      });
      el('friendLink').value = '';
      el('friendName').value = '';
      setStatus('pairStatus', 'Friend handheld paired!', true);
      await loadStatus();
    } catch (err) {
      setStatus('pairStatus', err.message, false);
    }
  };

  el('saveGroupBtn').onclick = async () => {
    try {
      const members = Array.from(document.querySelectorAll('.group-member-cb:checked')).map((cb) => cb.value);
      await api('/api/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          group_chat_enabled: el('groupChatEnabled').checked,
          group_members: members
        })
      });
      setStatus('groupStatus', 'Group settings saved!', true);
      await loadStatus();
    } catch (err) {
      setStatus('groupStatus', err.message, false);
    }
  };

  loadStatus().catch((err) => setStatus('botStatus', err.message, false));
})();
