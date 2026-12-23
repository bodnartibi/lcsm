// Unit tests of index.html's functions, run in its frame. Results go to
// #out, one "PASS: ..." or "FAIL: ..." per line, then "DONE".
window.addEventListener('load', () => {
    const out = [];
    const w = document.getElementById('page').contentWindow;
    const run = (code) => w.eval(code);
    const check = (name, ok, detail) => out.push((ok ? 'PASS: ' : 'FAIL: ') + name + (ok || detail === undefined ? '' : ` (${JSON.stringify(detail)})`));
    const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

    try {
        // --- text ---
        const esc = run('escapeHtml(`<b class="x">Tom & Jerry\'s</b>`)');
        check('escapeHtml escapes markup and quotes', esc === '&lt;b class=&quot;x&quot;&gt;Tom &amp; Jerry&#39;s&lt;/b&gt;', esc);
        check('escapeHtml of nothing is empty', run('escapeHtml(null) + escapeHtml(undefined)') === '');

        check('viewerCount: none for an offline stream', run('viewerCount({available: false, viewers: 5})') === 0);
        check('viewerCount: the number of a live one', run('viewerCount({available: true, viewers: "3"})') === 3);
        check('viewerCount: 0 when unknown', run('viewerCount({available: true})') === 0);

        check('streamDetails: the description alone', run('streamDetails({description: "Main stage", sources_total: 1, sources_up: 1, available: true})') === 'Main stage');
        const d2 = run('streamDetails({description: "Main", sources_total: 2, sources_up: 1, available: true})');
        check('streamDetails: CDNs only with several', d2 === 'Main · Live on 1/2 CDNs', d2);
        check('streamDetails: offline', run('streamDetails({sources_total: 3, sources_up: 0, available: false})') === 'Offline on 0/3 CDNs');

        // --- delay settings ---
        check('playerSettings: none keeps the hls.js defaults', same(run('playerSettings({})'), {}));
        const ps = run('playerSettings({player: {live_sync_segments: 2, max_latency_segments: 5, catch_up_rate: 1.2}})');
        check('playerSettings: as hls.js options', same(ps, {liveSyncDurationCount: 2, liveMaxLatencyDurationCount: 5, maxLiveSyncPlaybackRate: 1.2}), ps);

        const clock = (offsetMs) => run(`noteServerClock({headers: {get: () => new Date(Date.now() + ${offsetMs}).toUTCString()}}); clockOffsetMs`);
        const ahead = clock(10000);
        check('noteServerClock: a clock 10 s ahead is corrected', ahead > 8500 && ahead < 11600, ahead);
        check('noteServerClock: a small difference is ignored (whole seconds)', clock(800) === 0);
        run('clockOffsetMs = 1234');
        run('noteServerClock({headers: {get: () => null}})');
        check('noteServerClock: no Date header changes nothing', run('clockOffsetMs') === 1234);
        run('clockOffsetMs = 0');

        // --- chat ---
        const line = run('chatLine({name: "Ann", tag: "00ff", text: "<img src=x onerror=alert(1)>", time: 0})');
        check('chatLine: what people write stays text', line.querySelector('img') === null && line.querySelector('.chat-text').textContent === '<img src=x onerror=alert(1)>');
        check('chatLine: name, tag, and a colour from the tag', line.querySelector('.chat-name').textContent === 'Ann' &&
            line.querySelector('.chat-tag').textContent === '#00ff' && line.querySelector('.chat-name').style.color !== '');
        check('randomID: 32 hex digits, different each time', /^[0-9a-f]{32}$/.test(run('randomID()')) && run('randomID() !== randomID()'));

        // --- the player, with a stand-in for hls.js ---
        run(`
            window.fakes = [];
            class FakeHls {
                static isSupported() { return true; }
                constructor(config) { this.config = config; this.calls = []; this.handlers = {}; fakes.push(this); }
                loadSource(url) { this.url = url; }
                attachMedia() {}
                on(event, fn) { this.handlers[event] = fn; }
                emit(event, data) { this.handlers[event](event, data); }
                startLoad() { this.calls.push('startLoad'); }
                recoverMediaError() { this.calls.push('recover'); }
                destroy() { this.calls.push('destroy'); }
            }
            FakeHls.Events = {FRAG_LOADED: 'frag', MANIFEST_PARSED: 'parsed', ERROR: 'error'};
            FakeHls.ErrorTypes = {NETWORK_ERROR: 'net', MEDIA_ERROR: 'media'};
            window.Hls = FakeHls;
            window.fakeVideo = () => ({readyState: 4, play: () => Promise.resolve(), canPlayType: () => '',
                                       addEventListener() {}, getAttribute() { return null; }});
            window.events = [];
            window.newPlayer = (hlsOptions) => startPlayer(fakeVideo(), 'https://tv.test/live/a/playlist.m3u8', {
                onReady: () => events.push('ready'), onFail: (m) => events.push('fail: ' + m), hls: hlsOptions || {}});
        `);
        run('fakes.length = 0; events.length = 0; window.p = newPlayer({liveSyncDurationCount: 2})');
        check('startPlayer passes the delay settings to hls.js', run('fakes[0].config.liveSyncDurationCount === 2 && fakes[0].config.enableWorker === true'));
        run('fakes[0].emit("parsed")');
        check('... calls onReady when the playlist is there', run('events.join()') === 'ready');
        run('fakes[0].emit("error", {fatal: false, type: "net"})');
        check('... ignores errors that are not fatal', run('fakes[0].calls.length') === 0);
        run('fakes[0].emit("error", {fatal: true, type: "net"}); fakes[0].emit("error", {fatal: true, type: "net"})');
        check('... retries the same CDN twice', run('fakes[0].calls.join()') === 'startLoad,startLoad' && run('fakes.length') === 1);
        run('fakes[0].emit("error", {fatal: true, type: "net"})');
        check('... then starts over from the url (the core picks another CDN)', run('fakes[0].calls.includes("destroy") && fakes.length === 2 && fakes[1].url === fakes[0].url'));
        run('fakes[1].emit("error", {fatal: true, type: "net"}); fakes[1].emit("frag"); fakes[1].emit("error", {fatal: true, type: "net"}); fakes[1].emit("error", {fatal: true, type: "net"})');
        check('... a loaded segment resets the count of network errors', run('fakes.length') === 2);

        run('fakes.length = 0; events.length = 0; window.p = newPlayer()');
        run('for (let i = 0; i < 3; i++) fakes[0].emit("error", {fatal: true, type: "media"})');
        check('... recovers from media errors three times', run('fakes[0].calls.join()') === 'recover,recover,recover' && run('events.length') === 0);
        run('fakes[0].emit("error", {fatal: true, type: "media"})');
        check('... then gives up and says so', run('events.join()').startsWith('fail: Playback failed') && run('fakes[0].calls.includes("destroy")'));
        run('fakes[0].emit("error", {fatal: true, type: "other"})');
        check('... only once', run('events.length') === 1);

        run('fakes.length = 0; window.p = newPlayer(); clockOffsetMs = 0');
        run('fakes[0].playingDate = new Date(Date.now() - 4000)');
        const exact = run('p.delay()');
        check('delay: exact from the date times of the segments', exact && exact.exact === true && Math.abs(exact.seconds - 4) < 0.5, exact);
        run('clockOffsetMs = 2000');
        const shifted = run('p.delay()');
        check('delay: corrected by the server clock', shifted && Math.abs(shifted.seconds - 6) < 0.5, shifted);
        run('clockOffsetMs = 0; fakes[0].playingDate = null; fakes[0].latency = 7.5');
        check('delay: hls.js estimate without date times, not exact', same(run('p.delay()'), {seconds: 7.5, exact: false}));
        run('fakes[0].latency = NaN');
        check('delay: unknown', run('p.delay()') === null);
        run('p.stop()');
        check('stop: destroys the player; no delay afterwards', run('fakes[0].calls.includes("destroy") && p.delay() === null'));
    } catch (e) {
        out.push('FAIL: the tests stopped: ' + e);
    }
    out.push('DONE');
    document.getElementById('out').textContent = out.join('\n');
});
