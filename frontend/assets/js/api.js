// The one door to the Go side. Every request is App.Call(action, payload)
// through the Wails bridge; errors come back as ApiError so the UI can show
// them the same way wherever they came from.

import { t } from './i18n.js';

export const state = {
    user: '',
    sites: [],
    settings: {},
};

class ApiError extends Error {
    constructor(message, code, status) {
        super(message);
        this.name = 'ApiError';
        this.code = code;
        this.status = status;
    }
}

export { ApiError };

export async function call(action, payload = {}) {
    try {
        return await window.go.main.App.Call(action, payload);
    } catch (error) {
        const message = typeof error === 'string' ? error : (error?.message || t('err.request_failed'));
        throw new ApiError(message, 'error', 400);
    }
}

/**
 * Image bytes for the viewer, served by the Go side. `version` (the file's
 * mtime) keeps a rewritten file from being served from the webview cache.
 */
export function previewUrl(site, path, version = 0) {
    const params = new URLSearchParams({ site, path, v: String(version) });
    return `fb/preview?${params.toString()}`;
}

/**
 * A path the operating system handed over (a dropped file, a dialog pick) in
 * the app's own form: unchanged on Linux and macOS, "C:\x" → "/C:/x" on Windows.
 */
export function appPath(path) {
    if (/^[A-Za-z]:[\\/]/.test(path)) return `/${path.replace(/\\/g, '/')}`;
    return path;
}

export function site(id) {
    return state.sites.find((entry) => entry.id === id) || null;
}
