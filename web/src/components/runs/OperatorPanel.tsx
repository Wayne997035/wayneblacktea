import { useOperators } from '../../hooks/useOperators'

export function OperatorPanel() {
  const { data } = useOperators()

  return (
    <ul>
      {data?.operators.map((operator) => (
        <li key={operator.key}>{operator.key}</li>
      ))}
    </ul>
  )
}
