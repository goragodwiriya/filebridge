// Translation lookup for the browser half of the app.
//
// The Go side inlines the whole table for the active language into
// window.FB_I18N before any module runs, so t() never waits for a request and
// there is no flash of untranslated text. The tables are frontend/lang/*.json.

const bundle = window.FB_I18N || {};
const STRINGS = bundle.strings || {};

/** Active language code, e.g. "th". */
export const lang = bundle.code || 'en';

/** { code: label } for the switcher, in the order the server listed them. */
export const LANGUAGES = bundle.languages || { en: 'English' };

/**
 * Look a key up and fill its {placeholders}.
 *
 * A `count` placeholder also picks the "<key>_plural" entry when it is not 1,
 * which is how English gets "1 file" / "2 files" while Thai keeps one form.
 */
export function t(key, vars) {
    let text = STRINGS[key];
    if (text === undefined) return key;

    if (vars && vars.count !== undefined && Number(vars.count) !== 1 && STRINGS[`${key}_plural`]) {
        text = STRINGS[`${key}_plural`];
    }
    if (!vars) return text;

    return text.replace(/\{(\w+)\}/g, (match, name) => (vars[name] === undefined ? match : String(vars[name])));
}

/** Switch language: the Go side keeps the choice and renders the page again. */
export function setLanguage(code) {
    if (code === lang || !LANGUAGES[code]) return;
    window.go.main.App.Call('app.language', { code }).then(() => window.location.reload());
}
