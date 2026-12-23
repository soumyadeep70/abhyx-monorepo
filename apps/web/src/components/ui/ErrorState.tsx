export function ErrorState({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <div className="text-alert-700 rounded-md border border-alert-300 bg-alert-50 p-4 text-sm">
      <p className="font-medium text-alert-500">Something went wrong</p>
      <p className="mt-1 text-ink-600">{message}</p>
      {onRetry && (
        <button onClick={onRetry} className="btn-secondary mt-3">
          Try again
        </button>
      )}
    </div>
  );
}
