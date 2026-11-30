import {redact} from './assertions.js';
import {normalizeBackendUrl, transportMessage} from './connection.js';

export function flattenCollection(collection) {
  const result = [];
  function walk(items, parents, inherited) {
    for (const item of items || []) {
      const events = [...inherited, ...(item.event || [])];
      if (item.item) walk(item.item, [...parents, item.name], events);
      else if (item.request) result.push({
        key: item.name.split(' |')[0], name: item.name.split(' |').slice(1).join(' |') || item.name,
        folder: parents[0] || 'Bộ test', request: item.request, events
      });
    }
  }
  walk(collection.item, [], collection.event || []);
  return result;
}

export class ScriptSandbox {
  constructor(factory = () => new Worker(new URL('./sandbox.worker.js', import.meta.url), {type: 'module'})) {
    this.worker = factory(); this.pending = new Map(); this.counter = 0;
    this.worker.onmessage = event => {
      const item = this.pending.get(event.data.id);
      if (item) { clearTimeout(item.timer); this.pending.delete(event.data.id); item.resolve(event.data); }
    };
    this.worker.onerror = event => { for (const item of this.pending.values()) item.reject(new Error(event.message || 'Lỗi script')); this.pending.clear(); };
  }
  run(input) {
    const id = ++this.counter;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { this.pending.delete(id); reject(new Error('Script chạy quá thời gian cho phép')); }, 5000);
      this.pending.set(id, {resolve, reject, timer}); this.worker.postMessage({...input, id});
    });
  }
  close() {
    this.worker.terminate();
    for (const item of this.pending.values()) { clearTimeout(item.timer); item.reject(new Error('Phiên đã kết thúc')); }
    this.pending.clear();
  }
}

export class TestRunner {
  constructor(collection, {onEvent = () => {}, requestInput, workerFactory, webSocketFactory = url => new WebSocket(url), fetchImpl = fetch, assetBase = new URL('./data/', import.meta.url)} = {}) {
    this.collection = collection; this.all = flattenCollection(collection); this.onEvent = onEvent;
    // Browser fetch requires its Window/Worker receiver, never this TestRunner.
    this.webSocketFactory = webSocketFactory; this.wsCounter = 0; this.requestInput = requestInput; this.workerFactory = workerFactory; this.fetchImpl = fetchImpl.bind(globalThis); this.assetBase = assetBase;
    this.results = []; this.cursor = 0; this.status = 'idle'; this.env = {}; this.files = new Map(); this.sockets = new Map();
  }
  emit(type, extra = {}) { this.onEvent({type, cursor: this.cursor, status: this.status, results: this.results, plan: this.plan || [], ...extra}); }
  replace(text, locals = {}) {
    return String(text).replace(/\{\{\s*([^{}]+?)\s*\}\}/g, (all, key) => key === '$randomUUID' ? crypto.randomUUID() : (locals[key] ?? this.env[key] ?? all));
  }
  async ask(input) {
    if (this.stopped) throw new Error('Đã dừng');
    this.status = 'waiting'; this.emit('waiting', {input});
    const answer = await this.requestInput({...input, step: this.plan[this.cursor], cursor: this.cursor});
    if (this.stopped || answer?.action === 'stop') throw new Error('Đã dừng');
    this.status = 'running'; this.emit('running'); return answer;
  }
  pause() { this.pauseRequested = true; }
  stop() { this.stopped = true; this.abortController?.abort(); for (const socket of this.sockets.values()) socket.close(); this.emit('stop-requested'); }
  async start(config, folders) {
    if (this.status !== 'idle') throw new Error('Phiên này đã được bắt đầu');
    this.env = {...config}; this.env.base_url = normalizeBackendUrl(config.base_url);
    this.env.run_id ||= Date.now().toString(36) + '_' + crypto.randomUUID().slice(0, 8);
    this.env.product_name ||= 'PM_' + this.env.run_id;
    this.env.missing_id ||= crypto.randomUUID();
    const url = new URL(this.backendUrl || this.env.base_url);
    this.backendUrl = this.env.base_url;
    if (!['http:', 'https:'].includes(url.protocol)) throw new Error('URL backend phải là HTTP/HTTPS');
    this.plan = this.all.filter(step => folders.includes(step.folder) && !(config.account_mode === 'existing' && step.folder.startsWith('01 -')));
    if (!this.plan.length) throw new Error('Chọn ít nhất một nhóm test');
    this.startedAt = Date.now(); this.status = 'running'; this.emit('started');
    try {
      while (this.cursor < this.plan.length && !this.stopped) {
        const step = this.plan[this.cursor];
        if (this.pauseRequested) { this.pauseRequested = false; await this.ask({kind: 'pause', title: 'Phiên đang tạm dừng', description: 'Tiếp tục từ đúng bước hiện tại.'}); }
        let result;
        try {
          await this.prepare(step);
          if (!step.startedInput) step.startedInput = Date.now();
          this.emit('step-start', {step});
          result = await this.execute(step);
        } catch (error) {
          if (this.stopped) break;
          result = {status: 'failed', error: error.message, tests: [], duration: 0};
        }
        if (this.stopped) break;
        this.record(step, result);
        if (result.status === 'failed') {
          const answer = await this.ask({kind: 'failure', title: 'Bước kiểm tra chưa đạt', description: result.error || result.tests?.find(t => !t.passed)?.message || 'Response khác kết quả mong đợi.', step, result});
          if (answer.action === 'retry') {
            if (step.runtimeBody && step.runtimeBody.includes('"code"')) {
              try { const body = JSON.parse(step.runtimeBody); body.code = ''; step.runtimeBody = JSON.stringify(body); } catch {}
            }
            continue;
          }
          if (answer.action === 'skip-group') {
            const folder = step.folder; this.cursor++;
            while (this.cursor < this.plan.length && this.plan[this.cursor].folder === folder) {
              this.record(this.plan[this.cursor], {status: 'skipped', reason: 'Bạn bỏ qua các bước còn lại trong nhóm.'}); this.cursor++;
            }
            continue;
          }
        }
        this.cursor++;
      }
      this.status = this.stopped ? 'stopped' : 'finished';
    } catch (error) {
      this.status = this.stopped || error.message === 'Đã dừng' ? 'stopped' : 'error'; this.error = error.message;
    } finally {
      for (const ws of this.sockets.values()) ws.close();
      this.sandbox?.close(); this.emit('finished', {error: this.error});
    }
    return this.report();
  }
  record(step, result) {
    const previous = this.results.find(r => r.key === step.key);
    const attempts = previous ? [...(previous.attempts || []), {status: previous.status, code: previous.code}] : [];
    const entry = {key: step.key, name: step.name, folder: step.folder, method: step.request.method, ...result, attempts};
    const index = this.results.findIndex(r => r.key === step.key);
    if (index >= 0) this.results[index] = entry; else this.results.push(entry);
    this.emit('step-result', {step, result: entry});
  }
  async credentials(actor) {
    if (this.env[actor + '_email'] && this.env[actor + '_password']) return;
    const answer = await this.ask({kind: 'credentials', actor, title: actor === 'unverified' ? 'Tài khoản riêng cho case chưa verify' : `Thông tin tài khoản ${actor}`, description: actor === 'unverified' ? 'Dùng email mới, khác seller/buyer. Tài khoản này được cố ý giữ chưa xác thực.' : 'Nhập email và mật khẩu để chạy tiếp.'});
    this.env[actor + '_email'] = answer.email; this.env[actor + '_password'] = answer.password;
  }
  async ensureToken(actor) {
    const token = this.env[actor + '_token'];
    if (token) {
      let exp;
      try { exp = JSON.parse(atob(token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/'))).exp; } catch {}
      if (!Number.isFinite(exp) || exp * 1000 > Date.now() + 10000) return;
      this.sockets.get(actor)?.close(); this.sockets.delete(actor);
      delete this.env[actor + '_token'];
    }
    await this.credentials(actor);
    const response = await this.fetchImpl(this.backendUrl + '/api/users/login', {method: 'POST', credentials: 'omit', redirect: 'error', signal: AbortSignal.timeout(30000), headers: {'Content-Type': 'application/json'}, body: JSON.stringify({email: this.env[actor + '_email'], password: this.env[actor + '_password']})});
    const body = await response.json();
    if (!response.ok || !body.token) throw new Error(body.error || `Không đăng nhập được ${actor}`);
    this.env[actor + '_token'] = body.token;
  }
  async prepare(step) {
    const bearer = step.request.auth?.bearer?.find(a => a.key === 'token')?.value || '';
    const role = bearer.match(/^\{\{(seller|buyer)_token\}\}$/)?.[1];
    if (role) await this.ensureToken(role);
    if (step.folder.startsWith('04 -') && !this.env.live_id) {
      await this.ensureToken('seller'); await this.ensureToken('buyer');
      this.emit('system', {message: 'Tạo phiên live qua WebSocket…'});
      const reply = await this.wsRequest('seller', {type: 'live.create', payload: {title: 'Test Studio live'}});
      this.env.live_id = reply.id; this.liveOwned = true;
    }
    if (step.folder.startsWith('05 -') && !this.env.ended_live_id) {
      if (this.env.live_id && this.liveOwned) {
        this.emit('system', {message: 'Kết thúc live và xác nhận trạng thái…'});
        await this.wsRequest('seller', {type: 'live.end', payload: {livestream_id: this.env.live_id}});
        this.env.ended_live_id = this.env.live_id;
        await this.assertEnded(this.env.live_id);
      } else {
        this.emit('system', {message: 'Chuẩn bị live đã kết thúc qua WebSocket…'});
        const reply = await this.wsRequest('seller', {type: 'live.create', payload: {title: 'Test Studio ended live'}});
        await this.wsRequest('seller', {type: 'live.end', payload: {livestream_id: reply.id}});
        this.env.ended_live_id = reply.id;
        await this.assertEnded(reply.id);
      }
    }
    if (step.folder.startsWith('05 -') && !this.env.live_product_id) {
      await this.ensureToken('seller');
      this.emit('system', {message: 'Tạo sản phẩm test cho live đã kết thúc…'});
      const response = await this.fetchImpl(this.backendUrl + '/api/products', {
        method: 'POST', credentials: 'omit', redirect: 'error', signal: AbortSignal.timeout(30000),
        headers: {'Content-Type': 'application/json', Authorization: 'Bearer ' + this.env.seller_token},
        body: JSON.stringify({name: 'PM_ended_' + this.env.run_id, price: 100000, stock_quantity: 20})
      });
      const product = await response.json();
      if (response.status !== 201 || !product.id) throw new Error(product.error || 'Không chuẩn bị được sản phẩm cho live đã kết thúc');
      this.env.live_product_id = product.id;
    }
    if (step.key.startsWith('NEG-')) await this.credentials('unverified');
    let raw = step.runtimeBody ?? step.request.body?.raw ?? '';
    const url = typeof step.request.url === 'string' ? step.request.url : step.request.url.raw;
    if (url.endsWith('/api/users/verify') || step.key === 'RESET-002') {
      const body = JSON.parse(raw);
      if (!/^\d{6}$/.test(body.code || '')) {
        const actor = step.key === 'RESET-002' || body.email.includes('buyer') ? 'buyer' : 'seller';
        const answer = await this.ask({kind: 'otp', actor, email: this.env[actor + '_email'], reset: step.key === 'RESET-002', title: step.key === 'RESET-002' ? 'Nhập mã xác nhận đổi mật khẩu' : `Xác thực email ${actor}`, description: 'Nhập OTP 6 số từ email. Studio giữ nguyên bước này, không đăng ký lại.'});
        body.code = answer.code;
        if (answer.password) this.env.buyer_new_password = answer.password;
        step.runtimeBody = JSON.stringify(body);
      }
    }
    if (step.request.body?.mode === 'formdata') {
      for (const field of step.request.body.formdata || []) {
        if (field.type !== 'file' || this.files.has(field.src)) continue;
        if (field.src.endsWith('.txt')) {
          this.files.set(field.src, new File(['This is not an avatar image.'], 'invalid-avatar.txt', {type: 'text/plain'}));
        } else {
          const answer = await this.ask({kind: 'file', title: 'Chọn ảnh để kiểm tra upload', description: 'Dùng ảnh PNG của bạn hoặc ảnh mẫu đi kèm bộ test.'});
          if (answer.sample) {
            const blob = await (await this.fetchImpl(new URL('avatar.png', this.assetBase))).blob();
            this.files.set(field.src, new File([blob], 'avatar.png', {type: 'image/png'}));
          } else this.files.set(field.src, answer.file);
        }
      }
    }
  }
  async assertEnded(id) {
    const reply = await this.wsRequest('buyer', {type: 'live.get', payload: {livestream_id: id}});
    if (reply.status !== 'end') throw new Error('Phiên chưa kết thúc');
  }
  async wsRequest(actor, payload) {
    if (this.stopped) throw new Error('Đã dừng');
    await this.ensureToken(actor);
    let socket = this.sockets.get(actor);
    if (!socket || socket.readyState !== 1) {
      socket = this.webSocketFactory(this.backendUrl.replace(/^http/, 'ws') + '/api/ws'); this.sockets.set(actor, socket);
      await new Promise((resolve, reject) => {
        const cleanup = () => { clearTimeout(timer); socket.removeEventListener('open', opened); socket.removeEventListener('error', failed); socket.removeEventListener('close', failed); };
        const opened = () => { cleanup(); resolve(); };
        const failed = () => { cleanup(); reject(new Error(this.stopped ? 'Đã dừng' : 'Không mở được WebSocket')); };
        const timer = setTimeout(failed, 10000);
        socket.addEventListener('open', opened); socket.addEventListener('error', failed); socket.addEventListener('close', failed);
      });
      try { await this.wsExchange(socket, {type: 'authenticate', payload: {token: this.env[actor + '_token']}}); }
      catch (error) { socket.close(); this.sockets.delete(actor); throw error; }
    }
    return this.wsExchange(socket, payload);
  }
  wsExchange(socket, payload) {
    if (this.stopped) return Promise.reject(new Error('Đã dừng'));
    const id = 'studio-' + ++this.wsCounter;
    return new Promise((resolve, reject) => {
      const cleanup = () => { clearTimeout(timer); socket.removeEventListener('message', listener); socket.removeEventListener('close', closed); };
      const closed = () => { cleanup(); reject(new Error(this.stopped ? 'Đã dừng' : 'Mất kết nối WebSocket; kiểm tra trạng thái thao tác trước khi thử lại')); };
      const listener = event => {
        let body; try { body = JSON.parse(event.data); } catch { return; }
        if (body.type !== 'result' || body.request_id !== id) return;
        cleanup(); if (body.error) reject(new Error(body.error)); else resolve(body.data);
      };
      const timer = setTimeout(() => { cleanup(); reject(new Error('WebSocket không trả kết quả đúng hạn; không tự gửi lại thao tác')); }, 22000);
      socket.addEventListener('message', listener); socket.addEventListener('close', closed);
      socket.send(JSON.stringify({...payload, request_id: id}));
    });
  }
  async execute(step) {
    this.sandbox ||= new ScriptSandbox(this.workerFactory);
    const scripts = phase => step.events.filter(e => e.listen === phase).map(e => e.script.exec.join('\n'));
    const raw = step.runtimeBody ?? step.request.body?.raw ?? '';
    const pre = await this.sandbox.run({scripts: scripts('prerequest'), env: this.env, locals: {}, request: {raw}});
    if (this.stopped) throw new Error('Đã dừng');
    this.env = {...pre.env, base_url: this.backendUrl};
    if (pre.error) throw new Error(pre.error);
    if (pre.skip) return {status: 'skipped', reason: 'Script yêu cầu bỏ qua request.'};
    const path = typeof step.request.url === 'string' ? step.request.url : step.request.url.raw;
    const resolved = this.replace(path, pre.locals);
    if (resolved.includes('{{')) throw new Error('Chưa có đủ dữ liệu từ bước trước để tạo URL.');
    const url = new URL(resolved);
    if (url.origin !== new URL(this.backendUrl || this.env.base_url).origin || !url.pathname.startsWith(new URL(this.backendUrl || this.env.base_url).pathname.replace(/\/$/, '') + '/')) throw new Error('Request nằm ngoài backend đã cấu hình.');
    const headers = new Headers();
    for (const h of step.request.header || []) if (!h.disabled) headers.set(h.key, this.replace(h.value, pre.locals));
    const auth = step.request.auth;
    if (auth?.type === 'bearer') {
      const token = auth.bearer.find(a => a.key === 'token')?.value;
      headers.set('Authorization', 'Bearer ' + this.replace(token || '', pre.locals));
    }
    let body;
    if (step.request.body?.mode === 'raw') body = this.replace(pre.raw, pre.locals);
    else if (step.request.body?.mode === 'formdata') {
      body = new FormData();
      for (const field of step.request.body.formdata || []) {
        if (field.type === 'file') body.append(field.key, this.files.get(field.src));
        else body.append(field.key, this.replace(field.value || '', pre.locals));
      }
    }
    let requestBody = body instanceof FormData ? {file: '[file upload]'} : body;
    try { requestBody = JSON.parse(requestBody); } catch {}
    const sent = {url: url.href, request: redact(requestBody ?? null), requestHeaders: redact(Object.fromEntries(headers))};
    step.sent = sent;
    this.emit('request-ready', {step, sent});
    this.abortController = new AbortController();
    const timer = setTimeout(() => this.abortController.abort(), 30000); const started = performance.now();
    let response, text;
    try { response = await this.fetchImpl(url.href, {method: step.request.method, headers, body: ['GET', 'HEAD'].includes(step.request.method) ? undefined : body, signal: this.abortController.signal, credentials: 'omit', redirect: 'error'}); text = await response.text(); }
    catch (error) {
      return {...sent, status: 'failed', transportError: true, code: response?.status ?? null,
        error: transportMessage(error, step.request.method, url.href), tests: [], duration: Math.round(performance.now() - started)};
    }
    finally { clearTimeout(timer); }
    const duration = Math.round(performance.now() - started);
    const post = await this.sandbox.run({scripts: scripts('test'), env: this.env, locals: pre.locals, request: {raw: body instanceof FormData ? '' : body || ''}, response: {code: response.status, text, duration, headers: Object.fromEntries(response.headers)}});
    this.env = {...post.env, base_url: this.backendUrl};
    if (step.key === 'RESET-001' && response.status === 200) this.emailReady = true;
    let responseBody = text; try { responseBody = JSON.parse(text); } catch {}
    return {status: post.error || post.tests.some(t => !t.passed) ? 'failed' : 'passed', error: post.error, code: response.status, duration,
      tests: post.tests, ...sent, response: redact(responseBody), responseHeaders: redact(Object.fromEntries(response.headers))};
  }
  report() {
    return {name: this.collection.info?.name, startedAt: this.startedAt, status: this.status, cursor: this.cursor, total: this.plan?.length || 0,
      passed: this.results.filter(r => r.status === 'passed').length, failed: this.results.filter(r => r.status === 'failed').length,
      skipped: this.results.filter(r => r.status === 'skipped').length, results: this.results};
  }
}
