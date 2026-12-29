/**
 * Seconds from the first failure to the alert, as the hub counts them: the wait doubles
 * after each retry and never exceeds the check interval. 0 means the first failure alerts.
 */
export function alertDelay(retries: number, retryInterval: number, interval: number): number {
  let total = 0
  for (let i = 0; i < retries - 1; i++) total += Math.min(retryInterval * 2 ** i, interval)
  return total
}
