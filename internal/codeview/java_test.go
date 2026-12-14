package codeview

import "testing"

func TestJavaDeclarations(t *testing.T) {
	for _, tc := range []struct{ line, kind, name, signature string }{
		{"public final class Books<T> implements Store<T> {", "type", "Books", "public final class Books<T> implements Store<T>"},
		{"interface Reader extends AutoCloseable {", "type", "Reader", "interface Reader extends AutoCloseable"},
		{"public record Entry(String key) {}", "type", "Entry", "public record Entry(String key)"},
		{"@interface Tag {", "type", "Tag", "@interface Tag"},
		{"@Override public List<Book> all() { return store.all(); }", "method", "all", "public List<Book> all()"},
		{"String read(int page) throws IOException;", "method", "read", "String read(int page) throws IOException"},
		{"protected <T> T map(T value) {", "method", "map", "protected <T> T map(T value)"},
		{"@Inject private final BookStore store;", "field", "store", "private final BookStore store"},
		{"private static final String label = \"internal\";", "field", "label", "private static final String label"},
		{"import java. util .List;", "import", "java.util.List", "import java.util.List"},
		{"import static a.B.*;", "import", "a.B.*", "import static a.B.*"},
		{"Books.java", "file", "Books.java", "Books.java"},
	} {
		got := Java(tc.line)
		if got != (Declaration{tc.kind, tc.name, tc.signature}) {
			t.Errorf("%q => %+v", tc.line, got)
		}
	}
}

func TestIgnoreReferencesAndCalls(t *testing.T) {
	for _, line := range []string{"// public class Books {", "store.read();", "read();", "return read();", "new Books()", "public Books() {", "if (ready) {", "public void read(", "Class<?> c = Books.class;", "public class Books\nprivate int value;", "Book.java.bak"} {
		if got := Java(line); got.Kind != "" {
			t.Errorf("%q => %+v", line, got)
		}
	}
	if !ValidTarget("method", "getBook") || !ValidTarget("type", "书架") || !ValidTarget("file", "Books.java") {
		t.Fatal("rejected valid name")
	}
	for _, s := range []string{"Books.java()", "books.java.bak", "a/Books.java", "Books", "*.java"} {
		if ValidTarget("file", s) {
			t.Error(s)
		}
	}
}
