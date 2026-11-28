(function () {
  const menuItems = Array.from(document.querySelectorAll('#titleMenu .menu-item'));
  const soundToggle = document.getElementById('soundToggle');
  const stepTabs = Array.from(document.querySelectorAll('#setupTabs .step-tab'));
  const stepPanels = Array.from(document.querySelectorAll('[data-step-panel]'));
  const eqBars = Array.from(document.querySelectorAll('#heroEq span'));

  let activeIndex = 0;
  let soundOn = false;
  let audioCtx = null;
  let lastPadActionAt = 0;

  function ensureAudio() {
    if (!audioCtx) {
      const Ctx = window.AudioContext || window.webkitAudioContext;
      if (Ctx) {
        audioCtx = new Ctx();
      }
    }
    if (audioCtx && audioCtx.state === 'suspended') {
      audioCtx.resume().catch(function () {});
    }
    return audioCtx;
  }

  function playTone(freq, durationSec, type, gainPeak, delaySec) {
    if (!soundOn) return;
    const ctx = ensureAudio();
    if (!ctx) return;
    const now = ctx.currentTime + (delaySec || 0);
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = type || 'square';
    osc.frequency.setValueAtTime(freq, now);
    gain.gain.setValueAtTime(0.0001, now);
    gain.gain.exponentialRampToValueAtTime(gainPeak || 0.045, now + 0.008);
    gain.gain.exponentialRampToValueAtTime(0.0001, now + durationSec);
    osc.connect(gain);
    gain.connect(ctx.destination);
    osc.start(now);
    osc.stop(now + durationSec + 0.01);
  }

  function chimeMove() {
    playTone(523.25, 0.055, 'square', 0.035, 0);
  }

  function chimeSelect() {
    playTone(523.25, 0.06, 'triangle', 0.05, 0);
    playTone(659.25, 0.07, 'triangle', 0.05, 0.055);
    playTone(783.99, 0.11, 'square', 0.04, 0.11);
  }

  function toggleSound() {
    soundOn = !soundOn;
    soundToggle.setAttribute('aria-pressed', soundOn ? 'true' : 'false');
    soundToggle.textContent = soundOn ? '[SOUND: ON]' : '[SOUND: OFF]';
    if (soundOn) {
      playTone(440, 0.06, 'square', 0.04, 0);
      playTone(660, 0.09, 'square', 0.04, 0.065);
    }
  }

  function setMenuIndex(nextIndex, shouldChime) {
    if (menuItems.length === 0) return;
    const wrapped = (nextIndex + menuItems.length) % menuItems.length;
    if (wrapped === activeIndex && shouldChime) return;
    activeIndex = wrapped;
    menuItems.forEach(function (item, idx) {
      const isSelected = idx === activeIndex;
      item.classList.toggle('active', isSelected);
      const cursor = item.querySelector('.cursor');
      if (cursor) {
        cursor.textContent = isSelected ? '[▶]' : '[ ]';
      }
    });
    if (shouldChime) {
      chimeMove();
    }
  }

  function activateMenuItem(index) {
    const item = menuItems[index];
    if (!item) return;
    chimeSelect();
    const targetId = item.getAttribute('href');
    if (targetId && targetId.startsWith('#')) {
      const target = document.querySelector(targetId);
      if (target) {
        target.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
    }
  }

  function selectStep(stepNum, shouldChime) {
    stepTabs.forEach(function (tab) {
      const match = tab.getAttribute('data-step') === String(stepNum);
      tab.classList.toggle('active', match);
      tab.setAttribute('aria-selected', match ? 'true' : 'false');
    });
    stepPanels.forEach(function (panel) {
      const match = panel.getAttribute('data-step-panel') === String(stepNum);
      panel.classList.toggle('active', match);
      if (match) {
        panel.removeAttribute('hidden');
      } else {
        panel.setAttribute('hidden', '');
      }
    });
    if (shouldChime) {
      chimeMove();
    }
  }

  if (soundToggle) {
    soundToggle.addEventListener('click', toggleSound);
  }

  menuItems.forEach(function (item, idx) {
    item.addEventListener('mouseenter', function () {
      setMenuIndex(idx, false);
    });
    item.addEventListener('focus', function () {
      setMenuIndex(idx, false);
    });
    item.addEventListener('click', function (ev) {
      ev.preventDefault();
      setMenuIndex(idx, false);
      activateMenuItem(idx);
    });
  });

  stepTabs.forEach(function (tab) {
    tab.addEventListener('click', function () {
      selectStep(tab.getAttribute('data-step'), true);
    });
  });

  document.addEventListener('keydown', function (ev) {
    if (ev.metaKey || ev.ctrlKey || ev.altKey) return;
    const tag = (ev.target && ev.target.tagName) ? ev.target.tagName.toLowerCase() : '';
    if (tag === 'input' || tag === 'textarea') return;

    const key = ev.key;
    if (key === 'm' || key === 'M') {
      toggleSound();
      return;
    }
    if (key === 'ArrowUp' || key === 'w' || key === 'W') {
      ev.preventDefault();
      setMenuIndex(activeIndex - 1, true);
      return;
    }
    if (key === 'ArrowDown' || key === 's' || key === 'S') {
      ev.preventDefault();
      setMenuIndex(activeIndex + 1, true);
      return;
    }
    if (key === 'Enter' || key === ' ') {
      if (tag === 'button') return;
      ev.preventDefault();
      activateMenuItem(activeIndex);
    }
  });

  function pollGamepad() {
    if (navigator.getGamepads) {
      const pads = navigator.getGamepads();
      const now = performance.now();
      for (let i = 0; i < pads.length; i++) {
        const pad = pads[i];
        if (!pad) continue;
        if (now - lastPadActionAt < 180) break;

        const up = (pad.buttons[12] && pad.buttons[12].pressed) || (pad.axes[1] && pad.axes[1] < -0.5);
        const down = (pad.buttons[13] && pad.buttons[13].pressed) || (pad.axes[1] && pad.axes[1] > 0.5);
        const accept = (pad.buttons[0] && pad.buttons[0].pressed) || (pad.buttons[9] && pad.buttons[9].pressed);

        if (up) {
          lastPadActionAt = now;
          setMenuIndex(activeIndex - 1, true);
          break;
        }
        if (down) {
          lastPadActionAt = now;
          setMenuIndex(activeIndex + 1, true);
          break;
        }
        if (accept) {
          lastPadActionAt = now;
          activateMenuItem(activeIndex);
          break;
        }
      }
    }
    window.requestAnimationFrame(pollGamepad);
  }

  const reduceMotion = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  if (!reduceMotion && eqBars.length > 0) {
    let phase = 0;
    window.setInterval(function () {
      phase += 0.35;
      eqBars.forEach(function (bar, i) {
        const h = 4 + Math.round(5.5 * (0.5 + 0.5 * Math.sin(phase + i * 0.65)));
        bar.style.height = h + 'px';
      });
    }, 130);
  }

  if (window.requestAnimationFrame && navigator.getGamepads) {
    window.requestAnimationFrame(pollGamepad);
  }

  function initNetplayStage() {
    const canvas = document.getElementById('netplayCanvas');
    if (!canvas || !canvas.getContext) return;
    const ctx = canvas.getContext('2d');
    const phaseLabel = document.getElementById('netplayPhaseLabel');
    const tunnelPill = document.getElementById('netplayTunnelPill');
    const toggleBtn = document.getElementById('netplayToggleBtn');
    const replayBtn = document.getElementById('netplayReplayBtn');
    const stepBtns = Array.from(document.querySelectorAll('#netplaySteps .np-step'));

    const LOGICAL_W = 900;
    const LOGICAL_H = 310;
    const CYCLE_SEC = 9.0;
    const MONO = 'ui-monospace, "DejaVu Sans Mono", Menlo, Consolas, monospace';

    const nodes = [
      { x: 285, y: 158 },
      { x: 390, y: 108 },
      { x: 450, y: 162 },
      { x: 510, y: 210 },
      { x: 615, y: 158 }
    ];
    const edges = [
      [0, 1], [1, 2], [2, 3], [3, 4],
      [0, 2], [2, 4], [1, 4], [0, 3]
    ];
    const stars = [
      [62, 38], [148, 26], [238, 64], [330, 34], [430, 28], [568, 42], [685, 30], [802, 54],
      [96, 268], [218, 250], [344, 272], [552, 276], [712, 262], [842, 240]
    ];
    const packets = [
      { type: 'VOICE', color: '#f59e0b', route: [0, 1, 2, 4], start: 2.7, dur: 1.05 },
      { type: 'VOICE', color: '#f59e0b', route: [0, 2, 4], start: 3.15, dur: 0.95 },
      { type: 'INVITE', color: '#2dd4bf', route: [0, 3, 4], start: 3.65, dur: 1.05 },
      { type: 'INVITE', color: '#2dd4bf', route: [0, 1, 4], start: 4.15, dur: 0.95 },
      { type: 'NETPLAY', color: '#10b981', route: [0, 2, 4], start: 5.9, dur: 0.85 },
      { type: 'NETPLAY', color: '#10b981', route: [4, 1, 0], start: 6.5, dur: 0.85 },
      { type: 'NETPLAY', color: '#10b981', route: [0, 3, 4], start: 7.2, dur: 0.85 },
      { type: 'NETPLAY', color: '#10b981', route: [4, 2, 0], start: 7.85, dur: 0.85 }
    ];

    let simTime = reduceMotion ? 6.6 : 0;
    let isPlaying = !reduceMotion;
    let isVisible = true;
    let rafId = null;
    let lastTs = null;
    let lastPhase = 0;

    function syncCanvasResolution() {
      const rect = canvas.getBoundingClientRect();
      const cssW = rect.width || LOGICAL_W;
      const cssH = rect.height || LOGICAL_H;
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      const targetW = Math.round(cssW * dpr);
      const targetH = Math.round(cssH * dpr);
      if (canvas.width !== targetW || canvas.height !== targetH) {
        canvas.width = targetW;
        canvas.height = targetH;
      }
      ctx.setTransform(targetW / LOGICAL_W, 0, 0, targetH / LOGICAL_H, 0, 0);
    }

    function updateControlsUI(phase, linked) {
      if (phase !== lastPhase) {
        lastPhase = phase;
        if (phaseLabel) {
          if (phase === 1) phaseLabel.textContent = 'PHASE 1/3 · KID A SPEAKS & INVITES';
          else if (phase === 2) phaseLabel.textContent = 'PHASE 2/3 · YGGDRASIL MESH PACKETS';
          else phaseLabel.textContent = 'PHASE 3/3 · KID B RECEIVES & LINKS';
        }
        stepBtns.forEach(function (btn) {
          btn.classList.toggle('active', Number(btn.getAttribute('data-np-step')) === phase);
        });
      }
      if (tunnelPill) {
        tunnelPill.classList.toggle('linked', linked);
        tunnelPill.textContent = linked
          ? '127.0.0.1:55435 · NETPLAY LINKED'
          : '127.0.0.1:55435 · TCP+UDP';
      }
      if (toggleBtn) {
        toggleBtn.setAttribute('aria-pressed', isPlaying ? 'false' : 'true');
        toggleBtn.textContent = isPlaying ? '[PAUSE]' : '[PLAY]';
      }
    }

    function drawHandheld(x, y, opts) {
      const w = 136;
      const h = 104;
      ctx.fillStyle = '#050812';
      ctx.fillRect(x + 4, y + 4, w, h);

      ctx.fillStyle = '#182444';
      ctx.fillRect(x, y, w, h);
      ctx.strokeStyle = opts.borderColor;
      ctx.lineWidth = 2;
      ctx.strokeRect(x + 1, y + 1, w - 2, h - 2);

      // Handheld inner screen
      const sx = x + 16;
      const sy = y + 12;
      const sw = w - 32;
      const sh = 54;
      ctx.fillStyle = '#070b17';
      ctx.fillRect(sx, sy, sw, sh);
      ctx.strokeStyle = '#2c3e6b';
      ctx.lineWidth = 1;
      ctx.strokeRect(sx + 0.5, sy + 0.5, sw - 1, sh - 1);

      // D-pad & A/B/Y buttons
      ctx.fillStyle = '#334776';
      ctx.fillRect(x + 22, y + 76, 16, 6);
      ctx.fillRect(x + 27, y + 71, 6, 16);

      ctx.fillStyle = opts.highlightA ? '#f59e0b' : '#2f436e';
      ctx.fillRect(x + w - 26, y + 74, 8, 8);
      ctx.fillStyle = opts.highlightY ? '#2dd4bf' : '#2f436e';
      ctx.fillRect(x + w - 38, y + 78, 8, 8);

      // Name label inside top of screen
      ctx.font = 'bold 10px ' + MONO;
      ctx.fillStyle = '#94a3b8';
      ctx.textAlign = 'left';
      ctx.fillText(opts.name, sx + 6, sy + 13);

      ctx.textAlign = 'right';
      ctx.fillStyle = opts.ledColor;
      ctx.fillText(opts.badge, sx + sw - 6, sy + 13);

      // 8-bar pixel waveform inside handheld screen
      const bars = 9;
      const bw = 6;
      const gap = 3;
      const startX = sx + (sw - (bars * bw + (bars - 1) * gap)) / 2;
      const baseY = sy + sh - 8;
      for (let i = 0; i < bars; i++) {
        let barH = 4;
        if (opts.waveAmp > 0) {
          const wave = 0.5 + 0.5 * Math.sin(simTime * 11 + i * 0.9);
          barH = Math.round(5 + opts.waveAmp * 20 * wave);
        }
        ctx.fillStyle = i % 2 === 0 ? opts.waveColor : '#2dd4bf';
        ctx.fillRect(startX + i * (bw + gap), baseY - barH, bw, barH);
      }

      // Status strip below handheld
      ctx.font = 'bold 11px ' + MONO;
      ctx.textAlign = 'center';
      ctx.fillStyle = opts.statusColor;
      ctx.fillText(opts.statusText, x + w / 2, y + h + 20);
    }

    function drawBubble(cx, y, text, borderColor, accentColor) {
      const bw = 112;
      const bh = 26;
      const bx = cx - bw / 2;
      ctx.fillStyle = '#0d152b';
      ctx.fillRect(bx, y, bw, bh);
      ctx.strokeStyle = borderColor;
      ctx.lineWidth = 2;
      ctx.strokeRect(bx + 1, y + 1, bw - 2, bh - 2);
      // Pointer triangle
      ctx.fillStyle = borderColor;
      ctx.fillRect(cx - 4, y + bh, 8, 4);
      ctx.font = 'bold 12px ' + MONO;
      ctx.textAlign = 'center';
      ctx.fillStyle = accentColor;
      ctx.fillText(text, cx, y + 17);
    }

    function sampleRoute(route, progress) {
      const segs = route.length - 1;
      const scaled = Math.max(0, Math.min(segs, progress * segs));
      const idx = Math.min(segs - 1, Math.floor(scaled));
      const localT = scaled - idx;
      const a = nodes[route[idx]];
      const b = nodes[route[idx + 1]];
      return {
        x: a.x + (b.x - a.x) * localT,
        y: a.y + (b.y - a.y) * localT
      };
    }

    function renderFrame() {
      syncCanvasResolution();
      const t = simTime % CYCLE_SEC;
      let phase = 1;
      if (t >= 2.7 && t < 5.6) phase = 2;
      else if (t >= 5.6) phase = 3;

      const kidASpeaking = t < 2.9;
      const kidAInviting = t >= 1.7 && t < 3.9;
      const kidBReceiving = t >= 3.8 && t < 6.4;
      const linked = t >= 5.6;

      updateControlsUI(phase, linked);

      // Background + subtle pixel grid
      ctx.fillStyle = '#070b18';
      ctx.fillRect(0, 0, LOGICAL_W, LOGICAL_H);

      ctx.strokeStyle = 'rgba(44, 62, 107, 0.18)';
      ctx.lineWidth = 1;
      for (let gx = 0; gx <= LOGICAL_W; gx += 30) {
        ctx.beginPath();
        ctx.moveTo(gx + 0.5, 0);
        ctx.lineTo(gx + 0.5, LOGICAL_H);
        ctx.stroke();
      }
      for (let gy = 0; gy <= LOGICAL_H; gy += 30) {
        ctx.beginPath();
        ctx.moveTo(0, gy + 0.5);
        ctx.lineTo(LOGICAL_W, gy + 0.5);
        ctx.stroke();
      }

      stars.forEach(function (st, idx) {
        const pulse = 0.35 + 0.55 * (0.5 + 0.5 * Math.sin(simTime * 2 + idx));
        ctx.fillStyle = idx % 3 === 0 ? 'rgba(45, 212, 191, ' + pulse + ')' : 'rgba(241, 245, 249, ' + pulse + ')';
        ctx.fillRect(st[0], st[1], 2, 2);
      });

      // Top mesh header & bottom tunnel pill inside stage
      ctx.font = 'bold 11px ' + MONO;
      ctx.textAlign = 'center';
      ctx.fillStyle = '#2dd4bf';
      ctx.fillText('ENCRYPTED YGGDRASIL MESH (Ed25519)', 450, 34);

      const tunnelRectW = 248;
      const tunnelRectX = 450 - tunnelRectW / 2;
      const tunnelRectY = 258;
      ctx.fillStyle = linked ? 'rgba(16, 185, 129, 0.16)' : '#0c1328';
      ctx.fillRect(tunnelRectX, tunnelRectY, tunnelRectW, 26);
      ctx.strokeStyle = linked ? '#10b981' : '#35497a';
      ctx.lineWidth = 2;
      ctx.strokeRect(tunnelRectX + 1, tunnelRectY + 1, tunnelRectW - 2, 24);
      ctx.fillStyle = linked ? '#10b981' : '#94a3b8';
      ctx.fillText(linked ? 'NETPLAY LINKED · 127.0.0.1:55435' : 'TUNNEL STANDBY · 127.0.0.1:55435', 450, tunnelRectY + 17);

      // Lead links from handhelds into Yggdrasil edge relays
      ctx.strokeStyle = linked ? 'rgba(16, 185, 129, 0.7)' : 'rgba(45, 212, 191, 0.45)';
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.moveTo(192, 158);
      ctx.lineTo(nodes[0].x, nodes[0].y);
      ctx.moveTo(nodes[4].x, nodes[4].y);
      ctx.lineTo(708, 158);
      ctx.stroke();

      // Mesh edges
      edges.forEach(function (edge) {
        const a = nodes[edge[0]];
        const b = nodes[edge[1]];
        ctx.strokeStyle = linked ? 'rgba(16, 185, 129, 0.42)' : 'rgba(75, 108, 183, 0.45)';
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        ctx.moveTo(a.x, a.y);
        ctx.lineTo(b.x, b.y);
        ctx.stroke();
      });

      // Track active packets + node activation rings
      const nodeGlow = new Array(nodes.length).fill(0);
      const activePackets = [];
      packets.forEach(function (pkt) {
        const elapsed = t - pkt.start;
        if (elapsed >= 0 && elapsed <= pkt.dur) {
          const p = elapsed / pkt.dur;
          const pos = sampleRoute(pkt.route, p);
          activePackets.push({ pkt: pkt, p: p, pos: pos });
          const segPos = p * (pkt.route.length - 1);
          pkt.route.forEach(function (nodeIdx, hop) {
            const dist = Math.abs(segPos - hop);
            if (dist < 0.45) {
              nodeGlow[nodeIdx] = Math.max(nodeGlow[nodeIdx], 1 - dist / 0.45);
            }
          });
        }
      });

      // Draw Yggdrasil relay diamonds
      nodes.forEach(function (nd, idx) {
        const glow = nodeGlow[idx];
        if (glow > 0.05) {
          ctx.strokeStyle = 'rgba(45, 212, 191, ' + (glow * 0.7) + ')';
          ctx.lineWidth = 2;
          ctx.strokeRect(nd.x - 10 - glow * 5, nd.y - 10 - glow * 5, 20 + glow * 10, 20 + glow * 10);
        }
        ctx.fillStyle = glow > 0.2 ? '#f59e0b' : (linked ? '#10b981' : '#2dd4bf');
        ctx.save();
        ctx.translate(nd.x, nd.y);
        ctx.rotate(Math.PI / 4);
        ctx.fillRect(-6, -6, 12, 12);
        ctx.fillStyle = '#070b18';
        ctx.fillRect(-3, -3, 6, 6);
        ctx.restore();
      });

      // Draw packet comet trails, sparks & tags
      activePackets.forEach(function (item) {
        const { pkt, p, pos } = item;
        for (let tr = 1; tr <= 4; tr++) {
          const tp = Math.max(0, p - tr * 0.045);
          const tPos = sampleRoute(pkt.route, tp);
          ctx.globalAlpha = 0.55 - tr * 0.11;
          ctx.fillStyle = pkt.color;
          ctx.fillRect(tPos.x - 3, tPos.y - 3, 6, 6);
        }
        ctx.globalAlpha = 1;

        // Pixel sparks around packet head
        ctx.fillStyle = '#f8fafc';
        ctx.fillRect(pos.x - 5, pos.y - 5, 10, 10);
        ctx.fillStyle = pkt.color;
        ctx.fillRect(pos.x - 3, pos.y - 3, 6, 6);
        ctx.fillRect(pos.x - 9, pos.y + Math.sin(t * 30) * 4, 2, 2);
        ctx.fillRect(pos.x + 8, pos.y - Math.cos(t * 28) * 4, 2, 2);

        // Label badge above packet
        ctx.font = 'bold 10px ' + MONO;
        const tw = ctx.measureText(pkt.type).width + 10;
        ctx.fillStyle = 'rgba(7, 11, 24, 0.92)';
        ctx.fillRect(pos.x - tw / 2, pos.y - 24, tw, 14);
        ctx.strokeStyle = pkt.color;
        ctx.lineWidth = 1;
        ctx.strokeRect(pos.x - tw / 2 + 0.5, pos.y - 23.5, tw - 1, 13);
        ctx.fillStyle = pkt.color;
        ctx.textAlign = 'center';
        ctx.fillText(pkt.type, pos.x, pos.y - 13);
      });

      // Draw Kid A (Left) & Kid B (Right) handhelds
      drawHandheld(56, 104, {
        name: 'KID A',
        badge: kidASpeaking ? 'TALK' : (linked ? 'HOST' : 'READY'),
        ledColor: kidASpeaking ? '#f59e0b' : '#10b981',
        borderColor: kidASpeaking ? '#f59e0b' : (linked ? '#10b981' : '#2dd4bf'),
        waveAmp: kidASpeaking ? 1 : (linked ? 0.35 : 0.12),
        waveColor: '#f59e0b',
        highlightA: kidASpeaking,
        highlightY: kidAInviting || linked,
        statusText: kidAInviting ? 'PRESS Y · INVITE' : (kidASpeaking ? 'HOLD A · SPEAKING' : 'NETPLAY HOST'),
        statusColor: kidASpeaking ? '#f59e0b' : '#10b981'
      });

      const bActiveWave = t >= 4.2 && t < 7.8;
      drawHandheld(708, 104, {
        name: 'KID B',
        badge: linked ? 'LINKED' : (kidBReceiving ? 'INBOX' : 'LAN'),
        ledColor: linked ? '#10b981' : '#2dd4bf',
        borderColor: linked ? '#10b981' : (kidBReceiving ? '#f59e0b' : '#2dd4bf'),
        waveAmp: bActiveWave ? 0.9 : 0.12,
        waveColor: linked ? '#10b981' : '#f59e0b',
        highlightA: false,
        highlightY: linked,
        statusText: linked ? 'NETPLAY LINKED' : (kidBReceiving ? 'INCOMING VOICE!' : 'LISTENING MESH'),
        statusColor: linked ? '#10b981' : (kidBReceiving ? '#f59e0b' : '#94a3b8')
      });

      // Speech bubbles & incoming flash ring
      if (t < 3.4) {
        drawBubble(124, 54, '"Let\'s play!"', '#f59e0b', '#f8fafc');
      }
      if (t >= 3.7 && t < 6.1) {
        const ringAlpha = Math.max(0, 0.85 - (t - 3.7) * 0.35);
        ctx.strokeStyle = 'rgba(245, 158, 11, ' + ringAlpha + ')';
        ctx.lineWidth = 2;
        ctx.strokeRect(702, 98, 148, 116);
      }
      if (t >= 4.4 && t < 8.4) {
        drawBubble(776, 54, '"Let\'s play!"', '#10b981', '#10b981');
      }
    }

    function tick(ts) {
      if (!isPlaying || !isVisible || document.hidden) {
        rafId = null;
        lastTs = null;
        return;
      }
      if (lastTs !== null) {
        const dt = Math.min(0.1, (ts - lastTs) / 1000);
        simTime = (simTime + dt) % CYCLE_SEC;
      }
      lastTs = ts;
      renderFrame();
      rafId = window.requestAnimationFrame(tick);
    }

    function startLoop() {
      if (isPlaying && isVisible && !document.hidden && !rafId) {
        lastTs = null;
        rafId = window.requestAnimationFrame(tick);
      }
    }

    function stopLoop() {
      if (rafId) {
        window.cancelAnimationFrame(rafId);
        rafId = null;
      }
      lastTs = null;
    }

    if (toggleBtn) {
      toggleBtn.addEventListener('click', function () {
        isPlaying = !isPlaying;
        chimeMove();
        renderFrame();
        if (isPlaying) startLoop();
        else stopLoop();
      });
    }

    if (replayBtn) {
      replayBtn.addEventListener('click', function () {
        simTime = 0;
        isPlaying = true;
        chimeSelect();
        renderFrame();
        startLoop();
      });
    }

    stepBtns.forEach(function (btn) {
      btn.addEventListener('click', function () {
        const step = Number(btn.getAttribute('data-np-step'));
        if (step === 1) simTime = 0.4;
        else if (step === 2) simTime = 3.0;
        else simTime = 5.8;
        isPlaying = true;
        chimeMove();
        renderFrame();
        startLoop();
      });
    });

    if (window.ResizeObserver) {
      new ResizeObserver(renderFrame).observe(canvas);
    } else {
      window.addEventListener('resize', renderFrame);
    }

    if (window.IntersectionObserver) {
      const obs = new IntersectionObserver(function (entries) {
        isVisible = entries[0] ? entries[0].isIntersecting : true;
        if (isVisible) {
          renderFrame();
          startLoop();
        } else {
          stopLoop();
        }
      }, { threshold: 0.08 });
      obs.observe(canvas);
    }

    document.addEventListener('visibilitychange', function () {
      if (document.hidden) stopLoop();
      else {
        renderFrame();
        startLoop();
      }
    });

    renderFrame();
    startLoop();
  }

  initNetplayStage();
})();
