(() => {
  if (window !== window.top) return;

  // 当前 Wails 版本未暴露 WebView2 的新窗口事件，在默认导航前交给宿主。
  const open = (event) => {
    if (!event.isTrusted || event.defaultPrevented || event.button > 1) return;
    const link =
      event.target instanceof Element &&
      event.target.closest('a[target="_blank"]');
    if (
      !link ||
      link.origin === location.origin ||
      (link.protocol !== "https:" && link.protocol !== "http:")
    )
      return;
    event.preventDefault();
    window.chrome.webview.postMessage("qisheng:open-external:" + link.href);
  };
  document.addEventListener("click", open);
  document.addEventListener("auxclick", open);
})();
