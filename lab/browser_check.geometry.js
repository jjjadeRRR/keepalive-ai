async (page) => {
const layout = await page.evaluate(() => {
  const width = document.documentElement.clientWidth;
  const buttons = Array.from(document.querySelectorAll('button')).filter((button) =>
    ['Start Autonomous Mode', 'Pause', 'Emergency Stop'].includes(button.textContent?.trim() ?? ''));
  return {
    viewportWidth: width,
    documentWidth: document.documentElement.scrollWidth,
    mainWidth: document.querySelector('main')?.getBoundingClientRect().width,
    controls: buttons.map((button) => {
      const box = button.getBoundingClientRect();
      return { label: button.textContent?.trim(), left: Math.round(box.left), right: Math.round(box.right),
        top: Math.round(box.top), bottom: Math.round(box.bottom), disabled: button.disabled };
    }),
    overflow: Array.from(document.querySelectorAll('main *')).filter((element) => {
      const box = element.getBoundingClientRect();
      return box.width > 0 && (box.right > width + 1 || box.left < -1);
    }).slice(0, 15).map((element) => ({ tag: element.tagName, role: element.getAttribute('role'),
        label: element.getAttribute('aria-label'), className: element.className,
        right: Math.round(element.getBoundingClientRect().right) })),
  };
});
if (layout.documentWidth > layout.viewportWidth + 1 || layout.controls.some((button) =>
    button.left < 0 || button.right > layout.viewportWidth || button.top < 0 || button.bottom > 844)) {
  throw new Error('Main controls or document overflow the mobile viewport');
}
return layout;
}
