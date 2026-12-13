/** Same-origin panel API client with CSRF and optional abort support. */
export function createAPI(options = {}) {
  const base = options.base || '/panel/api/';
  const controllers = new Set();

  async function api(path, opts = {}) {
    const headers = Object.assign({ 'X-WB2A-CSRF': '1' }, opts.headers || {});
    if (opts.body) headers['Content-Type'] = 'application/json';
    const controller = opts.signal ? null : (typeof AbortController === 'function' ? new AbortController() : null);
    const signal = opts.signal || (controller && controller.signal);
    if (controller) controllers.add(controller);
    try {
      const response = await fetch(base + path, Object.assign({}, opts, {
        headers,
        credentials: 'same-origin',
        cache: 'no-store',
        signal,
      }));
      if (response.status === 401 && path !== 'auth/login' && path !== 'auth/state') {
        if (options.onUnauthorized) options.onUnauthorized({ path, response });
        const error = new Error('登录已失效，请重新登录');
        error.status = 401;
        throw error;
      }
      const data = await response.json().catch(() => ({}));
      if (!response.ok) {
        const error = new Error(data.error || ('HTTP ' + response.status));
        error.status = response.status;
        throw error;
      }
      return data;
    } catch (error) {
      if (error && error.name === 'AbortError') error.aborted = true;
      throw error;
    } finally {
      if (controller) controllers.delete(controller);
    }
  }

  api.abort = () => {
    for (const controller of controllers) controller.abort();
    controllers.clear();
  };
  return api;
}
