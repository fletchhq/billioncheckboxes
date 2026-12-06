// Click is a short synthesized tick for your own toggles. It is off until
// the person turns it on, and the AudioContext starts on that gesture.
export class Click {
  constructor() {
    this.on = localStorage.getItem("obc.sound") === "1";
    this.ac = null;
  }

  set(on) {
    this.on = on;
    localStorage.setItem("obc.sound", on ? "1" : "0");
    if (on) this.play(true);
  }

  play(checked) {
    if (!this.on) return;
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return;
    this.ac ||= new AC();
    const ac = this.ac, t = ac.currentTime, o = ac.createOscillator(), g = ac.createGain(), f = ac.createBiquadFilter();
    o.type = "triangle";
    o.frequency.setValueAtTime(checked ? 1650 : 1100, t);
    o.frequency.exponentialRampToValueAtTime(checked ? 900 : 620, t + 0.05);
    f.type = "lowpass";
    f.frequency.value = 3200;
    g.gain.setValueAtTime(0.0001, t);
    g.gain.exponentialRampToValueAtTime(0.16, t + 0.004);
    g.gain.exponentialRampToValueAtTime(0.0001, t + 0.07);
    o.connect(f).connect(g).connect(ac.destination);
    o.start(t);
    o.stop(t + 0.08);
  }
}
