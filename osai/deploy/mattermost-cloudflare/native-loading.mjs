// The native splash owns its spinner and input blocking. The status shares its
// center line and is only enabled when its retirement observer is running.
export const nativeLoading = `<div id="osai-native-loading" role="status" hidden style="position:fixed;z-index:1001;pointer-events:none;top:calc(50% + 66px);inset-inline:0;text-align:center;padding:0 12px;color:#0a1730;font:600 16px/1.4 system-ui,sans-serif"><span style="display:inline-block;background:#fbf8f1;border-radius:8px;padding:4px 10px">Loading OSAI Defense workspace&hellip;</span></div>`;

export const nativeLoadingScript = `(function () {
  if (!window.MutationObserver || !window.requestAnimationFrame || !document.elementFromPoint) return;
  var status;
  var frame;
  var observer = new MutationObserver(refresh);
  var timer = setTimeout(stop, 15000);
  function stop() {
    observer.disconnect();
    clearTimeout(timer);
    if (frame) cancelAnimationFrame(frame);
    document.removeEventListener('transitionend', refresh);
    if (status) status.remove();
  }
  function painted(element) {
    var box = element.getBoundingClientRect();
    var left = Math.max(box.left, 0), right = Math.min(box.right, innerWidth);
    var top = Math.max(box.top, 0), bottom = Math.min(box.bottom, innerHeight);
    if (right <= left || bottom <= top) return false;
    var hit = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
    return hit && element.contains(hit);
  }
  function check() {
    frame = 0;
    var app = document.getElementById('root');
    if (!app) return;
    var candidates = app.querySelectorAll(
      '#channelHeaderDropdownButton:not([disabled]), #post_textbox:not([disabled]), ' +
      '#channel_view #app-content.GlobalThreads, ' +
      'main h1, main h2, [role="main"] h1, [role="main"] h2, [role="dialog"] button:not([disabled]), ' +
      '.error-page, .error__container, [role="alert"]'
    );
    if (Array.prototype.some.call(candidates, painted)) stop();
  }
  function refresh() {
    if (!status) {
      status = document.getElementById('osai-native-loading');
      if (!status) return;
      status.hidden = false;
    }
    if (!frame) frame = requestAnimationFrame(check);
  }
  observer.observe(document.documentElement, {subtree:true, childList:true, attributes:true, attributeFilter:['class','style','hidden','disabled']});
  document.addEventListener('transitionend', refresh);
  refresh();
}());`;
