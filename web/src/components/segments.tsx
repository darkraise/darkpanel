import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"

// Segments picks one of a few short choices, all in sight. For more, use Picker.
export function Segments({ id, label, value, options, error, onChange }: { id: string; label: string; value: string; options: [value: string, label: string][]; error?: string; onChange: (value: string) => void }) {
  return (
    <div className="flex min-w-0 flex-col items-start gap-2">
      <span id={id} className="text-sm font-medium">
        {label}
      </span>
      <SegmentGroup value={value} onValueChange={onChange} aria-labelledby={id} aria-describedby={error !== undefined ? `${id}-note` : undefined} variant="outline">
        <SegmentGroupIndicator />
        {options.map(([v, text]) => (
          <SegmentGroupItem key={v} value={v}>
            {text}
          </SegmentGroupItem>
        ))}
      </SegmentGroup>
      {error !== undefined && (
        <p id={`${id}-note`} className="text-sm wrap-anywhere text-destructive-text">
          {error}
        </p>
      )}
    </div>
  )
}
