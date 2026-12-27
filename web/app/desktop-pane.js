// The member surface is a sibling native web view. The existing platform rail
// keeps its real navigation handlers, keyboard controls and accessibility tree.
(() => {
  const rail = document.getElementById('platformRail');
  const bridge = window.webkit?.messageHandlers?.workspacePane;
  if (!rail || !bridge) return;
  const background = [...document.querySelectorAll('.app-shell > :not(#platformRail)')];
  let saved = [];
  let open = false;
  function layout() {
    if (open) bridge.postMessage({edge: rail.getBoundingClientRect().right, theme: document.documentElement.dataset.theme});
  }
  const size = new ResizeObserver(layout);
  const theme = new MutationObserver(layout);
  function close() {
    if (!open) return;
    open = false;
    size.disconnect(); theme.disconnect();
    window.removeEventListener('resize', layout);
    delete document.body.dataset.memberPane;
    for (const [node,inert] of saved) node.inert = inert;
    saved = [];
  }
  window.MeldLoopPaneHost = {
    open() {
      if (!open) {
        open = true;
        saved = background.map(node => [node,node.inert]);
        for (const [node] of saved) node.inert = true;
        document.body.dataset.memberPane = 'true';
        size.observe(rail); theme.observe(document.documentElement,{attributes:true,attributeFilter:['data-theme']});
        window.addEventListener('resize',layout);
      }
      layout();
    }, close
  };
  rail.addEventListener('click', e => {
    if (open && e.target.closest('.nav[data-view], #userBadge')) {
      close(); bridge.postMessage({leave:true});
    }
  }, true);
})();
