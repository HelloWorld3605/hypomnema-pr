package clientapi

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #1791): a Task's kind comes back from the list and from the Task's own page.
func TestTaskKindIsReturnedByListAndDetail(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	c, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run := w.createRun(c, "kinds")
	kinds := []openapi.TaskKind{openapi.Broad, openapi.Narrow, openapi.Quick}
	var specs []openapi.NewTask
	for _, k := range kinds {
		specs = append(specs, openapi.NewTask{Ref: string(k), Spec: string(k), Kind: &k})
	}
	made, err := c.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{Tasks: specs})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, made.StatusCode(), string(made.Body))

	list, err := c.ListTasksWithResponse(ctx, &openapi.ListTasksParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, list.StatusCode(), string(list.Body))
	require.Len(t, list.JSON200.Data, 3)

	for _, task := range list.JSON200.Data {
		assert.Equal(t, task.Spec, string(task.Kind), "list kind of %s", task.Spec)

		detail, err := c.GetTaskWithResponse(ctx, task.Id)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, detail.StatusCode(), string(detail.Body))
		assert.Equal(t, task.Spec, string(detail.JSON200.Kind), "detail kind of %s", task.Spec)
	}
}

// Every field of Task is a field of TaskDetail, so a new one cannot be dropped from the detail.
func TestTaskDetailHasEveryFieldOfTask(t *testing.T) {
	t.Parallel()

	detail := reflect.TypeFor[openapi.TaskDetail]()
	for f := range reflect.TypeFor[openapi.Task]().Fields() {
		got, ok := detail.FieldByName(f.Name)
		require.True(t, ok, "TaskDetail lacks %s", f.Name)
		assert.Equal(t, f.Type, got.Type, f.Name)
	}
}
