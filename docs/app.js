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
})();
