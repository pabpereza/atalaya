/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package a2a

// What the platform's agents add to plain A2A, inside what A2A leaves open
// (the metadata of a status update and its data parts). An agent that does
// not know about it is still a valid agent: its conversation just shows no
// tool calls of its own telling.

// MetadataEvent is the key, in the metadata of a status update, that tells
// what kind of progress the update reports.
const MetadataEvent = "atalaya.dev/event"

// EventTool is the value of MetadataEvent for a tool call: the update's
// data part is a ToolEvent.
const EventTool = "tool"

// ToolEvent is what an agent tells about one of its tool calls: once when
// it starts and once when it ends.
type ToolEvent struct {
	CallID    string `json:"callId"`
	Connector string `json:"connector"`
	Tool      string `json:"tool"`
	// Arguments is a JSON object, as text.
	Arguments string `json:"arguments,omitempty"`
	// Status is "started", "succeeded", "failed" or "denied".
	Status     string `json:"status"`
	Message    string `json:"message,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}
