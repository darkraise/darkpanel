// FieldProblem says what is wrong with the field that id is the aria-describedby of.
export function FieldProblem({ id, text }: { id: string; text: string | undefined }) {
  if (text === undefined) return null
  return (
    <p id={id} className="text-sm text-destructive-text">
      {text}
    </p>
  )
}
