export async function retryWithDelay<T>(
  fn: () => Promise<T>,
  maxRetries: number = 10,
  delay: number = 50,
  onRetry?: (attempt: number, error: Error) => void
): Promise<T> {
  let lastError: Error;
  
  for (let i = 0; i <= maxRetries; i++) {
    try {
      return await fn();
    } catch (error) {
      lastError = error as Error;
      
      if (i === maxRetries) {
        throw lastError;
      }
      
      // 调用重试回调（如果提供）
      if (onRetry) {
        onRetry(i + 1, lastError);
      }
      
      // 等待指定延迟后重试
      await new Promise(resolve => setTimeout(resolve, delay));
    }
  }
  
  throw lastError!;
}
