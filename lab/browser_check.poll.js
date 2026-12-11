async (page) => {
  const updated = page.getByText('Status refreshes every 5 seconds', { exact: false });
  const before = await updated.textContent();
  await page.waitForFunction((previous) => Array.from(document.querySelectorAll('span')).some(
    (element) => element.textContent?.startsWith('Status refreshes every 5 seconds') && element.textContent !== previous,
  ), before, { timeout: 15000 });
  const saved = await page.evaluate(async () => {
    const response = await fetch('/api/keepalive/status', { headers: {
      Authorization: 'Bearer ' + localStorage.getItem('aiops_auth_token'),
    } });
    const status = await response.json();
    return { mode: status.mode, savedInterval: status.config.interval_seconds,
      taskOneStatus: status.tasks.find((task) => task.id === 1)?.status };
  });
  const result = {
    ...saved, draftInterval: await page.getByLabel('Polling interval (seconds)').inputValue(),
    startDisabled: await page.getByRole('button', { name: 'Start Autonomous Mode', exact: true }).isDisabled(),
    testDisabled: await page.getByRole('button', { name: 'Test connections', exact: true }).isDisabled(),
    unsavedNotice: await page.getByText('Unsaved changes. Save before testing or starting.', { exact: true }).isVisible(),
    pollUpdated: (await updated.textContent()) !== before,
  };
  if (result.draftInterval !== '17' || result.savedInterval !== 5 || !result.pollUpdated
      || !result.startDisabled || !result.testDisabled || !result.unsavedNotice || result.mode !== 'paused') {
    throw new Error('Dirty configuration preservation failed: ' + JSON.stringify(result));
  }
  return result;
}
